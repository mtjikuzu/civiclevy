package duplicate

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	refusalTargetEntry       = "identity-entry"
	refusalTargetReservation = "identity-reservation"
	refusalTargetRecheck     = "identity-recheck"
	refusalTargetCandidate   = "identity-candidate"

	refusalReasonDuplicate  = "duplicate_identity"
	refusalReasonForbidden  = "forbidden"
	refusalReasonNotFound   = "not_found"
	refusalReasonConflict   = "already_resolved"
	refusalReasonValidation = "validation_failed"

	channelService   = "service"
	channelStaff     = "staff"
	fallbackOffice   = "unassigned"
	purposeDuplicate = "duplicate_prevention"
	purposeReview    = audit.PurposeDuplicateReview
	outcomeSuccess   = "success"
)

// Service reserves identity keys and persists possible-match review work.
type Service struct {
	store *store.Store
	pack  *countrypack.Pack
	audit *audit.Writer
	clock clock.Clock
}

// NewService builds the duplicate prevention service from a validated country
// pack and store.
func NewService(st *store.Store, pack *countrypack.Pack, writer *audit.Writer, c clock.Clock) *Service {
	if writer == nil {
		writer = audit.NewWriter(c)
	}
	return &Service{store: st, pack: pack, audit: writer, clock: c}
}

func validateApplicationRevision(application string, revision int) error {
	if strings.TrimSpace(application) == "" || revision < 1 {
		return domain.ErrInvalid
	}
	return nil
}

func defaultLineage(lineage, application string) string {
	if strings.TrimSpace(lineage) == "" {
		return application
	}
	return lineage
}

func officeOr(office, fallback string) string {
	if strings.TrimSpace(office) == "" {
		return fallback
	}
	return office
}

func (s *Service) fullKey(subject Subject) (Key, error) {
	key, complete, err := NormalizeKey(subject, s.pack)
	if err != nil {
		return Key{}, err
	}
	if !complete {
		return Key{}, ErrIncompleteIdentity
	}
	return key, nil
}

func (s *Service) refusal(ctx context.Context, db store.DBTX, actor domain.PrincipalID, office, requestID, target, reason string) error {
	purpose, channel := purposeDuplicate, channelService
	if target == refusalTargetCandidate {
		purpose, channel = purposeReview, channelStaff
	}
	return s.audit.RecordActionFailed(ctx, db, audit.Event{
		Actor:       actor,
		Office:      officeOr(office, fallbackOffice),
		Channel:     channel,
		Purpose:     purpose,
		Correlation: requestID,
		Target:      target,
		TargetKind:  target,
		Reason:      reason,
	})
}

func (s *Service) history(ctx context.Context, db store.DBTX, r audit.HistoryRecord) error {
	if r.Office == "" {
		r.Office = fallbackOffice
	}
	if r.Channel == "" {
		r.Channel = channelService
	}
	return s.audit.WriteHistory(ctx, db, r)
}

// CheckEntry compares a supplied key against pending and historical records
// across every office. A partial draft warns without reserving; a complete
// exact collision is refused without naming any candidate or party.
func (s *Service) CheckEntry(ctx context.Context, cmd EntryCommand) (EntryResult, error) {
	var result EntryResult
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		res, err := s.checkEntryInTx(ctx, tx, cmd)
		if errors.Is(err, ErrDuplicateIdentity) {
			if auditErr := s.refusal(ctx, tx, cmd.Actor, cmd.Office, cmd.RequestID, refusalTargetEntry, refusalReasonDuplicate); auditErr != nil {
				return auditErr
			}
			outcomeErr = err
			return nil
		}
		if err != nil {
			return err
		}
		result = res
		return nil
	})
	if err != nil {
		return EntryResult{}, err
	}
	if outcomeErr != nil {
		return EntryResult{}, outcomeErr
	}
	return result, nil
}

// CheckEntryTx performs the entry comparison inside a caller transaction.
func (s *Service) CheckEntryTx(ctx context.Context, tx pgx.Tx, cmd EntryCommand) (EntryResult, error) {
	res, err := s.checkEntryInTx(ctx, tx, cmd)
	if errors.Is(err, ErrDuplicateIdentity) {
		if auditErr := s.refusal(ctx, tx, cmd.Actor, cmd.Office, cmd.RequestID, refusalTargetEntry, refusalReasonDuplicate); auditErr != nil {
			return EntryResult{}, auditErr
		}
	}
	return res, err
}

func (s *Service) checkEntryInTx(ctx context.Context, db store.DBTX, cmd EntryCommand) (EntryResult, error) {
	key, complete, err := NormalizeKey(cmd.Subject, s.pack)
	if err != nil {
		return EntryResult{}, err
	}
	if !complete {
		return EntryResult{Complete: false, Warning: WarningIncompleteIdentity}, nil
	}
	blocked, err := findBlockingRecord(ctx, db, key, cmd.Application, "")
	if err != nil {
		return EntryResult{}, err
	}
	if blocked {
		return EntryResult{}, ErrDuplicateIdentity
	}
	return EntryResult{Complete: true}, nil
}

// Reserve reserves a submission's exact identity key in its own transaction.
// A duplicate returns ErrDuplicateIdentity without disclosing the holder.
func (s *Service) Reserve(ctx context.Context, cmd ReservationCommand) (Reservation, error) {
	var out Reservation
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rec, err := s.reserveInTx(ctx, tx, cmd)
		if errors.Is(err, ErrDuplicateIdentity) {
			if auditErr := s.refusal(ctx, tx, cmd.Actor, cmd.Office, cmd.RequestID, refusalTargetReservation, refusalReasonDuplicate); auditErr != nil {
				return auditErr
			}
			outcomeErr = err
			return nil
		}
		if err != nil {
			return err
		}
		out = rec
		return nil
	})
	if err != nil {
		return Reservation{}, err
	}
	if outcomeErr != nil {
		return Reservation{}, outcomeErr
	}
	return out, nil
}

// ReserveTx reserves an exact submission key inside the caller's transaction,
// enforcing at most one winner for a key through database constraints.
func (s *Service) ReserveTx(ctx context.Context, tx pgx.Tx, cmd ReservationCommand) (Reservation, error) {
	rec, err := s.reserveInTx(ctx, tx, cmd)
	if errors.Is(err, ErrDuplicateIdentity) {
		if auditErr := s.refusal(ctx, tx, cmd.Actor, cmd.Office, cmd.RequestID, refusalTargetReservation, refusalReasonDuplicate); auditErr != nil {
			return Reservation{}, auditErr
		}
	}
	return rec, err
}

func (s *Service) reserveInTx(ctx context.Context, tx pgx.Tx, cmd ReservationCommand) (Reservation, error) {
	if err := validateApplicationRevision(cmd.Application, cmd.Revision); err != nil {
		return Reservation{}, err
	}
	key, err := s.fullKey(cmd.Subject)
	if err != nil {
		return Reservation{}, err
	}
	now := s.clock.Now().UTC()
	existing, found, err := loadPendingByApplication(ctx, tx, cmd.Application, true)
	if err != nil {
		return Reservation{}, err
	}
	if found {
		return s.updateExistingReservation(ctx, tx, cmd, existing, key, now)
	}
	blocked, err := findBlockingRecord(ctx, tx, key, cmd.Application, cmd.ExcludeParty)
	if err != nil {
		return Reservation{}, err
	}
	if blocked {
		return Reservation{}, ErrDuplicateIdentity
	}
	if cmd.ExcludeParty != "" {
		excluded, excludedFound, err := loadBlockingByPartyKey(ctx, tx, key, cmd.ExcludeParty)
		if err != nil {
			return Reservation{}, err
		}
		if excludedFound {
			return excluded, nil
		}
	}
	rec := newReservation(cmd, key, now, s.pack.Edition)
	inserted, err := insertReservation(ctx, tx, rec)
	if err != nil {
		return Reservation{}, err
	}
	if !inserted {
		return Reservation{}, ErrDuplicateIdentity
	}
	if err := s.writeReservationHistory(ctx, tx, reservationHistoryParams{
		actor: cmd.Actor, requestID: cmd.RequestID, rec: rec,
		action: HistoryActionReserved, previous: "", next: StatePending, changed: reservationKeyFields(),
	}); err != nil {
		return Reservation{}, err
	}
	return rec, nil
}

func newReservation(cmd ReservationCommand, key Key, now time.Time, packVersion string) Reservation {
	return Reservation{
		Reference:    "identity-" + strings.ToLower(rand.Text()),
		Key:          key,
		OfficialName: cmd.Subject.OfficialName,
		TradingName:  cmd.Subject.TradingName,
		TradingNames: cmd.Subject.TradingNames,
		Gender:       cmd.Subject.Gender,
		TradeNumber:  cmd.Subject.TradeNumber,
		BirthDate:    cmd.Subject.BirthDate,
		Locality:     cmd.Subject.Locality,
		Application:  cmd.Application,
		Revision:     cmd.Revision,
		Lineage:      defaultLineage(cmd.Lineage, cmd.Application),
		Party:        cmd.Party,
		Office:       officeOr(cmd.Office, fallbackOffice),
		State:        StatePending,
		PackVersion:  packVersion,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
}

func reservationKeyFields() []string {
	return []string{"kind", "issuer", "document_kind", "number"}
}

func (s *Service) updateExistingReservation(ctx context.Context, tx pgx.Tx, cmd ReservationCommand, existing Reservation, key Key, now time.Time) (Reservation, error) {
	updated := existing
	updated.Key = key
	updated.OfficialName = cmd.Subject.OfficialName
	updated.TradingName = cmd.Subject.TradingName
	updated.TradingNames = cmd.Subject.TradingNames
	updated.Gender = cmd.Subject.Gender
	updated.TradeNumber = cmd.Subject.TradeNumber
	updated.BirthDate = cmd.Subject.BirthDate
	updated.Locality = cmd.Subject.Locality
	updated.Revision = cmd.Revision
	updated.Lineage = defaultLineage(cmd.Lineage, cmd.Application)
	updated.Party = cmd.Party
	updated.Office = officeOr(cmd.Office, existing.Office)
	updated.PackVersion = s.pack.Edition
	updated.UpdatedAt = now
	if existing.Key == key {
		return s.updateSameKeyReservation(ctx, tx, cmd, existing, updated)
	}
	blocked, err := findBlockingRecord(ctx, tx, key, existing.Application, cmd.ExcludeParty)
	if err != nil {
		return Reservation{}, err
	}
	if blocked {
		return Reservation{}, ErrDuplicateIdentity
	}
	if err := swapReservationKey(ctx, tx, updated); err != nil {
		return Reservation{}, err
	}
	changed := append(reservationKeyFields(), reservationChangedFields(existing, updated)...)
	if err := s.writeReservationHistory(ctx, tx, reservationHistoryParams{
		actor: cmd.Actor, requestID: cmd.RequestID, rec: updated,
		action: HistoryActionExchanged, previous: StatePending, next: StatePending, changed: changed,
	}); err != nil {
		return Reservation{}, err
	}
	return updated, nil
}

func (s *Service) updateSameKeyReservation(ctx context.Context, tx pgx.Tx, cmd ReservationCommand, existing, updated Reservation) (Reservation, error) {
	changed := reservationChangedFields(existing, updated)
	if len(changed) == 0 {
		return existing, nil
	}
	if err := updateReservationSameKey(ctx, tx, updated); err != nil {
		return Reservation{}, err
	}
	if err := s.writeReservationHistory(ctx, tx, reservationHistoryParams{
		actor: cmd.Actor, requestID: cmd.RequestID, rec: updated,
		action: HistoryActionReserved, previous: StatePending, next: StatePending, changed: changed,
	}); err != nil {
		return Reservation{}, err
	}
	return updated, nil
}

func reservationChangedFields(old, updated Reservation) []string {
	changed := make([]string, 0)
	if old.Revision != updated.Revision {
		changed = append(changed, "revision")
	}
	if old.OfficialName != updated.OfficialName {
		changed = append(changed, "official_name")
	}
	if old.TradingName != updated.TradingName {
		changed = append(changed, "trading_name")
	}
	if !slices.Equal(old.TradingNames, updated.TradingNames) {
		changed = append(changed, "trading_names")
	}
	if old.Gender != updated.Gender {
		changed = append(changed, "gender")
	}
	if old.TradeNumber != updated.TradeNumber {
		changed = append(changed, "trade_number")
	}
	if old.BirthDate != updated.BirthDate {
		changed = append(changed, "birth_date")
	}
	if old.Locality != updated.Locality {
		changed = append(changed, "locality")
	}
	if old.Party != updated.Party {
		changed = append(changed, "party")
	}
	if old.Office != updated.Office {
		changed = append(changed, "office")
	}
	if old.Lineage != updated.Lineage {
		changed = append(changed, "lineage")
	}
	return changed
}

type reservationHistoryParams struct {
	actor     domain.PrincipalID
	requestID string
	rec       Reservation
	action    string
	previous  string
	next      string
	changed   []string
}

func (s *Service) writeReservationHistory(ctx context.Context, tx pgx.Tx, p reservationHistoryParams) error {
	return s.history(ctx, tx, audit.HistoryRecord{
		Target:               p.rec.Reference,
		TargetRevision:       p.rec.Revision,
		Action:               p.action,
		Actor:                p.actor,
		Office:               p.rec.Office,
		Outcome:              outcomeSuccess,
		PreviousState:        p.previous,
		NextState:            p.next,
		ChangedFields:        p.changed,
		Purpose:              purposeDuplicate,
		Channel:              channelService,
		CorrelationReference: p.requestID,
	})
}

// Recheck compares the original full identity key again, excluding the
// request's own reservation and a verified same-party record when supplied.
func (s *Service) Recheck(ctx context.Context, cmd CheckCommand) error {
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := s.RecheckTx(ctx, tx, cmd)
		if errors.Is(err, ErrDuplicateIdentity) {
			outcomeErr = err
			return nil
		}
		return err
	})
	if err != nil {
		return err
	}
	if outcomeErr != nil {
		return outcomeErr
	}
	return nil
}

// RecheckTx performs the final exact-key recheck inside the caller's
// transaction. Any failure stops processing rather than looking clear.
func (s *Service) RecheckTx(ctx context.Context, tx pgx.Tx, cmd CheckCommand) error {
	if strings.TrimSpace(cmd.Application) == "" {
		return domain.ErrInvalid
	}
	if err := s.checkExactInTx(ctx, tx, cmd.Application, cmd.ExcludeParty, cmd.Subject); err != nil {
		if errors.Is(err, ErrDuplicateIdentity) {
			if auditErr := s.refusal(ctx, tx, cmd.Actor, cmd.Office, cmd.RequestID, refusalTargetRecheck, refusalReasonDuplicate); auditErr != nil {
				return auditErr
			}
		}
		return err
	}
	return nil
}

func (s *Service) checkExactInTx(ctx context.Context, db store.DBTX, application, excludeParty string, subject Subject) error {
	key, err := s.fullKey(subject)
	if err != nil {
		return err
	}
	blocked, err := findBlockingRecord(ctx, db, key, application, excludeParty)
	if err != nil {
		return err
	}
	if blocked {
		return ErrDuplicateIdentity
	}
	return nil
}

// Screen evaluates the pack name rule and prior rejection screening and
// persists every candidate with its reason for the application revision.
func (s *Service) Screen(ctx context.Context, cmd ScreeningCommand) (Screening, error) {
	var out Screening
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		res, err := s.screenInTx(ctx, tx, cmd)
		if err != nil {
			return err
		}
		out = res
		return nil
	})
	if err != nil {
		return Screening{}, err
	}
	return out, nil
}

// ScreenTx evaluates and persists review candidates inside the caller's
// transaction.
func (s *Service) ScreenTx(ctx context.Context, tx pgx.Tx, cmd ScreeningCommand) (Screening, error) {
	return s.screenInTx(ctx, tx, cmd)
}

func (s *Service) screenInTx(ctx context.Context, tx pgx.Tx, cmd ScreeningCommand) (Screening, error) {
	if err := validateApplicationRevision(cmd.Application, cmd.Revision); err != nil {
		return Screening{}, err
	}
	key, err := s.fullKey(cmd.Subject)
	if err != nil {
		return Screening{}, err
	}
	lineage := defaultLineage(cmd.Lineage, cmd.Application)
	records, err := listScreeningRecords(ctx, tx, key.Kind, cmd.Application, lineage, cmd.ExcludeParty)
	if err != nil {
		return Screening{}, err
	}
	now := s.clock.Now().UTC()
	office := officeOr(cmd.Office, fallbackOffice)
	candidates := s.buildCandidates(cmd, key, records, office, now)
	if !cmd.SkipProfileKeys {
		keyCandidates, err := s.buildKeyCandidates(ctx, tx, cmd, office, now)
		if err != nil {
			return Screening{}, err
		}
		candidates = append(candidates, keyCandidates...)
	}
	return s.persistScreening(ctx, tx, cmd, office, candidates)
}

// ScreenExactTx links a failed reservation or final recheck to the winning
// record independently of name similarity and lineage.
func (s *Service) ScreenExactTx(ctx context.Context, tx pgx.Tx, cmd ScreeningCommand) (Screening, error) {
	key, err := s.fullKey(cmd.Subject)
	if err != nil {
		return Screening{}, err
	}
	winner, found, err := loadBlockingRecord(ctx, tx, key, cmd.Application, cmd.ExcludeParty)
	if err != nil {
		return Screening{}, err
	}
	if !found {
		// The key was released concurrently. Roll back so the caller can retry.
		return Screening{}, domain.NewConflict(domain.ReasonReservationConflict, "/identity", "identity reservation changed concurrently")
	}
	office := officeOr(cmd.Office, fallbackOffice)
	match := NameMatchResult{
		Criterion: CriterionExactIdentity, Reason: "identity key matches a reserved identity",
		Score: 100, Band: MatchBandBlocking, Matched: true,
	}
	candidate := s.reviewCandidate(cmd, winner, match, office, s.clock.Now().UTC())
	return s.persistScreening(ctx, tx, cmd, office, []Candidate{candidate})
}

func (s *Service) persistScreening(ctx context.Context, tx pgx.Tx, cmd ScreeningCommand, office string, candidates []Candidate) (Screening, error) {
	contacts, err := s.contactCandidates(ctx, tx, cmd, office, s.clock.Now().UTC())
	if err != nil {
		return Screening{}, err
	}
	candidates = append(candidates, contacts...)
	inserted := 0
	for _, candidate := range candidates {
		added, insertErr := insertCandidate(ctx, tx, candidate)
		if insertErr != nil {
			return Screening{}, insertErr
		}
		if added {
			inserted++
		}
	}
	if inserted > 0 {
		if err := s.history(ctx, tx, audit.HistoryRecord{
			Target:               cmd.Application,
			TargetRevision:       cmd.Revision,
			Action:               HistoryActionReviewScreened,
			Actor:                cmd.Actor,
			Office:               office,
			Outcome:              outcomeSuccess,
			ChangedFields:        []string{"review_candidates"},
			Reason:               fmt.Sprintf("%d candidate(s) added", inserted),
			Purpose:              purposeReview,
			Channel:              channelService,
			CorrelationReference: cmd.RequestID,
		}); err != nil {
			return Screening{}, err
		}
	}
	stored, err := listCandidates(ctx, tx, cmd.Application, cmd.Revision)
	if err != nil {
		return Screening{}, err
	}
	return Screening{
		Application:   cmd.Application,
		Revision:      cmd.Revision,
		Candidates:    stored,
		NewCandidates: inserted,
	}, nil
}

func (s *Service) buildCandidates(cmd ScreeningCommand, key Key, records []Reservation, office string, now time.Time) []Candidate {
	candidates := make([]Candidate, 0)
	for _, rec := range records {
		match := s.candidateFor(key, cmd.Subject, rec)
		if !match.Matched {
			continue
		}
		candidates = append(candidates, s.reviewCandidate(cmd, rec, match, office, now))
	}
	return candidates
}

func (s *Service) reviewCandidate(cmd ScreeningCommand, rec Reservation, match NameMatchResult, office string, now time.Time) Candidate {
	evidence := corroboration(cmd.Subject, rec)
	for _, field := range match.FieldScores {
		if field.Score > 0 && (field.Field == "gender" || field.Field == "trade_number" || field.Field == CompanyDocumentKind) {
			evidence = append(evidence, field.Field)
		}
	}
	return Candidate{
		Application:          cmd.Application,
		Revision:             cmd.Revision,
		CandidateReference:   rec.Reference,
		CandidateKind:        rec.State,
		CandidateApplication: rec.Application,
		Criterion:            match.Criterion,
		Reason:               match.Reason,
		Corroboration:        evidence,
		Score:                match.Score,
		MatchBand:            match.Band,
		FieldScores:          match.FieldScores,
		Office:               office,
		Resolution:           ResolutionOpen,
		PackVersion:          s.pack.Edition,
		CreatedAt:            now,
	}
}

func (s *Service) buildKeyCandidates(ctx context.Context, db store.DBTX, cmd ScreeningCommand,
	office string, now time.Time) ([]Candidate, error) {
	out := make([]Candidate, 0)
	bank := NormalizeBankReference(cmd.Subject.BankReference)
	matches, err := listBankKeyMatches(ctx, db, bank, cmd.ExcludeParty)
	if err != nil {
		return nil, err
	}
	out = append(out, buildKeyCandidateList(cmd, matches, CriterionBankReference,
		"bank reference equals candidate bank reference", s.pack.Edition, office, now)...)
	lei := NormalizeLEI(cmd.Subject.LEI)
	matches, err = listLEIKeyMatches(ctx, db, lei, cmd.ExcludeParty)
	if err != nil {
		return nil, err
	}
	out = append(out, buildKeyCandidateList(cmd, matches, CriterionLEI,
		"lei equals candidate lei", s.pack.Edition, office, now)...)
	return out, nil
}

func buildKeyCandidateList(cmd ScreeningCommand, matches []keyMatch, criterion, reason, packVersion, office string,
	now time.Time) []Candidate {
	out := make([]Candidate, 0, len(matches))
	for _, match := range matches {
		if match.Reference == "" || match.Application == cmd.Application {
			continue
		}
		out = append(out, Candidate{
			Application:          cmd.Application,
			Revision:             cmd.Revision,
			CandidateReference:   match.Reference,
			CandidateKind:        match.State,
			CandidateApplication: match.Application,
			Criterion:            criterion,
			Reason:               reason,
			Corroboration:        []string{},
			MatchBand:            MatchBandBlocking,
			FieldScores:          []NameFieldScore{},
			Office:               office,
			Resolution:           ResolutionOpen,
			PackVersion:          packVersion,
			CreatedAt:            now,
		})
	}
	return out
}

func (s *Service) candidateFor(key Key, subject Subject, rec Reservation) NameMatchResult {
	if rec.State == StateRejected {
		if rec.Key != key {
			return NameMatchResult{}
		}
		return NameMatchResult{
			Criterion:   CriterionPriorRejection,
			Reason:      "candidate was previously rejected for the same identity key",
			Score:       100,
			Band:        MatchBandBlocking,
			FieldScores: []NameFieldScore{},
			Matched:     true,
		}
	}
	left := Names{OfficialName: subject.OfficialName, TradingName: subject.TradingName, TradingNames: subject.TradingNames}
	right := Names{OfficialName: rec.OfficialName, TradingName: rec.TradingName, TradingNames: rec.TradingNames}
	return scoreNames(s.pack, left, right, corroboratingFields(s.pack.Similarity, subject, rec))
}

// Candidates returns the persisted candidates for an application revision.
func (s *Service) Candidates(ctx context.Context, application string, revision int) ([]Candidate, error) {
	if err := validateApplicationRevision(application, revision); err != nil {
		return nil, err
	}
	return listCandidates(ctx, s.store, application, revision)
}

func validateResolveCommand(cmd ResolveCommand) error {
	if strings.TrimSpace(cmd.Application) == "" || cmd.Revision < 1 ||
		strings.TrimSpace(cmd.CandidateReference) == "" {
		return domain.ErrInvalid
	}
	if cmd.Resolution != ResolutionDistinct && cmd.Resolution != ResolutionConfirmed {
		return domain.ErrInvalid
	}
	if strings.TrimSpace(cmd.Reason) == "" {
		return domain.NewError(domain.CodeInvalid, "resolution reason is required")
	}
	return nil
}

func isRefusal(err error) bool {
	return errors.Is(err, domain.ErrForbidden) || errors.Is(err, domain.ErrNotFound) ||
		errors.Is(err, domain.ErrConflict) || errors.Is(err, domain.ErrInvalid)
}

func refusalReason(err error) string {
	switch {
	case errors.Is(err, domain.ErrForbidden):
		return refusalReasonForbidden
	case errors.Is(err, domain.ErrNotFound):
		return refusalReasonNotFound
	case errors.Is(err, domain.ErrConflict):
		return refusalReasonConflict
	case errors.Is(err, domain.ErrInvalid):
		return refusalReasonValidation
	default:
		return "refused"
	}
}

func refusalOffice(actor auth.Principal) string {
	if actor.Office != "" {
		return string(actor.Office)
	}
	return fallbackOffice
}

// Resolve records an independent checker resolution for one candidate.
func (s *Service) Resolve(ctx context.Context, cmd ResolveCommand) (Candidate, error) {
	if err := validateResolveCommand(cmd); err != nil {
		return Candidate{}, err
	}
	var out Candidate
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		candidate, err := s.resolveCoreInTx(ctx, tx, cmd)
		if isRefusal(err) {
			if auditErr := s.refusal(ctx, tx, cmd.Actor.ID, refusalOffice(cmd.Actor), cmd.RequestID, refusalTargetCandidate, refusalReason(err)); auditErr != nil {
				return auditErr
			}
			outcomeErr = err
			return nil
		}
		if err != nil {
			return err
		}
		out = candidate
		return nil
	})
	if err != nil {
		return Candidate{}, err
	}
	if outcomeErr != nil {
		return Candidate{}, outcomeErr
	}
	return out, nil
}

// ResolveTx records a candidate resolution inside the caller's transaction.
func (s *Service) ResolveTx(ctx context.Context, tx pgx.Tx, cmd ResolveCommand) (Candidate, error) {
	if err := validateResolveCommand(cmd); err != nil {
		return Candidate{}, err
	}
	candidate, err := s.resolveCoreInTx(ctx, tx, cmd)
	if isRefusal(err) {
		if auditErr := s.refusal(ctx, tx, cmd.Actor.ID, refusalOffice(cmd.Actor), cmd.RequestID, refusalTargetCandidate, refusalReason(err)); auditErr != nil {
			return Candidate{}, auditErr
		}
	}
	return candidate, err
}

func (s *Service) resolveCoreInTx(ctx context.Context, tx pgx.Tx, cmd ResolveCommand) (Candidate, error) {
	candidate, found, err := loadCandidateForUpdate(ctx, tx, cmd.Application, cmd.Revision, cmd.CandidateReference)
	if err != nil {
		return Candidate{}, err
	}
	if !found {
		return Candidate{}, domain.ErrNotFound
	}
	if err := s.authorizeChecker(cmd.Actor, candidate.Office, cmd.Contributors); err != nil {
		return Candidate{}, err
	}
	if !candidate.permitsResolution(cmd.Resolution) {
		return Candidate{}, domain.NewConflict(domain.ReasonResolutionNotAllowed, "/resolution", "candidate resolution does not allow this decision")
	}
	if candidate.Criterion == CriterionExactIdentity && cmd.Resolution == ResolutionDistinct {
		// Claim the released key before clearing the hold. A concurrent winner
		// leaves this case open and the application in review.
		if _, err := s.reserveInTx(ctx, tx, ReservationCommand{
			Application: cmd.Application, Revision: cmd.Revision, Lineage: cmd.Lineage, Subject: cmd.Subject,
			ExcludeParty: cmd.ExcludeParty, Actor: cmd.Actor.ID, Office: candidate.Office, RequestID: cmd.RequestID,
		}); err != nil {
			return Candidate{}, err
		}
	}
	now := s.clock.Now().UTC()
	candidate.Resolution = cmd.Resolution
	candidate.Reviewer = string(cmd.Actor.ID)
	candidate.ResolutionReason = cmd.Reason
	candidate.ResolvedAt = &now
	candidate.ResolutionSignature, err = s.signDisposition(dispositionPayload(candidate))
	if err != nil {
		return Candidate{}, err
	}
	resolved, err := resolveCandidateUpdate(ctx, tx, candidateResolution{
		application: cmd.Application, revision: cmd.Revision, reference: cmd.CandidateReference,
		resolution: cmd.Resolution, reviewer: string(cmd.Actor.ID), reason: cmd.Reason, now: now, signature: candidate.ResolutionSignature,
	})
	if err != nil {
		return Candidate{}, err
	}
	if !resolved {
		return Candidate{}, domain.NewConflict(domain.ReasonAlreadyResolved, "/candidate", "candidate is already resolved or changed")
	}
	if err := s.history(ctx, tx, audit.HistoryRecord{
		Target:         cmd.Application,
		TargetRevision: cmd.Revision,
		Metadata: map[string]any{"candidate_reference": candidate.CandidateReference, "resolution_signature": candidate.ResolutionSignature,
			"criterion": candidate.Criterion, "pack_version": candidate.PackVersion, "resolved_at": now.UTC().Format(time.RFC3339Nano)},
		Action:               HistoryActionCandidateResolved,
		Actor:                cmd.Actor.ID,
		Office:               candidate.Office,
		Outcome:              outcomeSuccess,
		PreviousState:        ResolutionOpen,
		NextState:            cmd.Resolution,
		ChangedFields:        []string{"resolution", "reviewer", "resolution_reason", "resolution_signature"},
		Reason:               cmd.Reason,
		Purpose:              purposeReview,
		Channel:              channelStaff,
		CorrelationReference: cmd.RequestID,
	}); err != nil {
		return Candidate{}, err
	}
	return candidate, nil
}

func (s *Service) authorizeChecker(actor auth.Principal, candidateOffice string, contributors []domain.PrincipalID) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleChecker) {
		return domain.ErrForbidden
	}
	if !actor.OfficeAssigned() || !actor.OfficeScoped(actor.Office) || !s.hasOffice(string(actor.Office)) {
		return domain.ErrForbidden
	}
	if err := auth.CheckSeparation(actor.ID, contributors); err != nil {
		return err
	}
	if string(actor.Office) != candidateOffice {
		return domain.ErrNotFound
	}
	return nil
}

func (s *Service) hasOffice(code string) bool {
	if s.pack == nil {
		return false
	}
	for _, office := range s.pack.Offices {
		if office.Code == code {
			return true
		}
	}
	return false
}

// CheckApproval reruns final exact rechecking and candidate screening and
// reports whether the current revision may be approved.
func (s *Service) CheckApproval(ctx context.Context, cmd ApprovalCommand) (ApprovalCheck, error) {
	var out ApprovalCheck
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		check, err := s.approvalInTx(ctx, tx, cmd)
		if errors.Is(err, ErrDuplicateIdentity) {
			if auditErr := s.refusal(ctx, tx, cmd.Actor, cmd.Office, cmd.RequestID, refusalTargetRecheck, refusalReasonDuplicate); auditErr != nil {
				return auditErr
			}
			outcomeErr = err
			return nil
		}
		if err != nil {
			return err
		}
		out = check
		return nil
	})
	if err != nil {
		return ApprovalCheck{}, err
	}
	if outcomeErr != nil {
		return ApprovalCheck{}, outcomeErr
	}
	return out, nil
}

// CheckApprovalTx runs the approval gate inside the caller's decision
// transaction. A newly discovered candidate is persisted and returns Held.
func (s *Service) CheckApprovalTx(ctx context.Context, tx pgx.Tx, cmd ApprovalCommand) (ApprovalCheck, error) {
	check, err := s.approvalInTx(ctx, tx, cmd)
	if errors.Is(err, ErrDuplicateIdentity) {
		if auditErr := s.refusal(ctx, tx, cmd.Actor, cmd.Office, cmd.RequestID, refusalTargetRecheck, refusalReasonDuplicate); auditErr != nil {
			return ApprovalCheck{}, auditErr
		}
	}
	return check, err
}

func (s *Service) approvalInTx(ctx context.Context, tx pgx.Tx, cmd ApprovalCommand) (ApprovalCheck, error) {
	if err := validateApplicationRevision(cmd.Application, cmd.Revision); err != nil {
		return ApprovalCheck{}, err
	}
	key, err := s.fullKey(cmd.Subject)
	if err != nil {
		return ApprovalCheck{}, err
	}
	blocked, err := findBlockingRecord(ctx, tx, key, cmd.Application, cmd.ExcludeParty)
	if err != nil {
		return ApprovalCheck{}, err
	}
	if blocked {
		return ApprovalCheck{}, ErrDuplicateIdentity
	}
	screening, err := s.screenInTx(ctx, tx, ScreeningCommand(cmd))
	if err != nil {
		return ApprovalCheck{}, err
	}
	return summarizeApproval(screening), nil
}

func summarizeApproval(screening Screening) ApprovalCheck {
	check := ApprovalCheck{
		Candidates:    screening.Candidates,
		NewCandidates: screening.NewCandidates,
	}
	for _, candidate := range screening.Candidates {
		if !candidate.Blocks() {
			continue
		}
		switch candidate.Resolution {
		case ResolutionOpen:
			check.Open++
		case ResolutionConfirmed:
			check.Confirmed++
		default:
		}
	}
	check.Held = check.Open > 0
	check.Allowed = check.Open == 0 && check.Confirmed == 0
	return check
}

// ConfirmPartyTx turns a pending reservation into an active party identity
// inside the caller's completion transaction.
func (s *Service) ConfirmPartyTx(ctx context.Context, tx pgx.Tx, cmd PartyCommand) (Reservation, error) {
	if strings.TrimSpace(cmd.Application) == "" || strings.TrimSpace(cmd.Party) == "" || cmd.Revision < 0 {
		return Reservation{}, domain.ErrInvalid
	}
	existing, found, err := loadPendingByApplication(ctx, tx, cmd.Application, true)
	if err != nil {
		return Reservation{}, err
	}
	if !found {
		return Reservation{}, domain.ErrNotFound
	}
	if cmd.Revision > 0 && cmd.Revision != existing.Revision {
		return Reservation{}, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "reservation revision does not match")
	}
	now := s.clock.Now().UTC()
	updated, err := updateStateByReference(ctx, tx, existing.Reference, StatePending, StateActive, cmd.Party, now)
	if err != nil {
		return Reservation{}, err
	}
	if !updated {
		return Reservation{}, domain.NewConflict(domain.ReasonInvalidState, pointerReservation, detailReservationStateChanged)
	}
	existing.State = StateActive
	existing.Party = cmd.Party
	existing.UpdatedAt = now
	if err := s.history(ctx, tx, audit.HistoryRecord{
		Target:               existing.Reference,
		TargetRevision:       existing.Revision,
		Action:               HistoryActionConfirmed,
		Actor:                cmd.Actor,
		Office:               officeOr(cmd.Office, existing.Office),
		Outcome:              outcomeSuccess,
		PreviousState:        StatePending,
		NextState:            StateActive,
		ChangedFields:        []string{"state", "party"},
		Purpose:              purposeDuplicate,
		Channel:              channelService,
		CorrelationReference: cmd.RequestID,
	}); err != nil {
		return Reservation{}, err
	}
	return existing, nil
}

// ActivePartyIdentityTx returns the party's active verified identity record.
// Callers use it to verify a replacement candidate against the current key.
func (s *Service) ActivePartyIdentityTx(ctx context.Context, tx pgx.Tx, party string,
	forUpdate bool) (Reservation, bool, error) {
	if strings.TrimSpace(party) == "" {
		return Reservation{}, false, domain.ErrInvalid
	}
	return loadActiveByParty(ctx, tx, party, forUpdate)
}

// ArchivePartyTx marks an active party identity historical while keeping it
// searchable for exact collisions.
func (s *Service) ArchivePartyTx(ctx context.Context, tx pgx.Tx, cmd TransitionCommand) (Reservation, error) {
	if strings.TrimSpace(cmd.Party) == "" {
		return Reservation{}, domain.ErrInvalid
	}
	existing, found, err := loadActiveByParty(ctx, tx, cmd.Party, true)
	if err != nil {
		return Reservation{}, err
	}
	if !found {
		return Reservation{}, domain.ErrNotFound
	}
	now := s.clock.Now().UTC()
	updated, err := updateStateByReference(ctx, tx, existing.Reference, StateActive, StateArchived, "", now)
	if err != nil {
		return Reservation{}, err
	}
	if !updated {
		return Reservation{}, domain.NewConflict(domain.ReasonInvalidState, pointerReservation, detailReservationStateChanged)
	}
	existing.State = StateArchived
	existing.UpdatedAt = now
	if err := s.writeTransitionHistory(ctx, tx, cmd, existing, HistoryActionArchived, StateActive, StateArchived); err != nil {
		return Reservation{}, err
	}
	return existing, nil
}

// RejectApplicationTx releases a pending reservation while keeping the
// rejected identity searchable for prior-rejection screening.
func (s *Service) RejectApplicationTx(ctx context.Context, tx pgx.Tx, cmd TransitionCommand) (Reservation, error) {
	return s.transitionPending(ctx, tx, cmd, StateRejected, HistoryActionRejected)
}

// ReleaseApplicationTx releases a pending reservation on cancellation.
func (s *Service) ReleaseApplicationTx(ctx context.Context, tx pgx.Tx, cmd TransitionCommand) (Reservation, error) {
	return s.transitionPending(ctx, tx, cmd, StateReleased, HistoryActionReleased)
}

func (s *Service) transitionPending(ctx context.Context, tx pgx.Tx, cmd TransitionCommand, nextState, action string) (Reservation, error) {
	if strings.TrimSpace(cmd.Application) == "" || strings.TrimSpace(cmd.Reason) == "" || cmd.Revision < 0 {
		return Reservation{}, domain.ErrInvalid
	}
	existing, found, err := loadPendingByApplication(ctx, tx, cmd.Application, true)
	if err != nil {
		return Reservation{}, err
	}
	if !found {
		return Reservation{}, domain.ErrNotFound
	}
	if cmd.Revision > 0 && cmd.Revision != existing.Revision {
		return Reservation{}, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "reservation revision does not match")
	}
	now := s.clock.Now().UTC()
	updated, err := updateStateByReference(ctx, tx, existing.Reference, StatePending, nextState, "", now)
	if err != nil {
		return Reservation{}, err
	}
	if !updated {
		return Reservation{}, domain.NewConflict(domain.ReasonInvalidState, pointerReservation, detailReservationStateChanged)
	}
	existing.State = nextState
	existing.UpdatedAt = now
	if err := s.writeTransitionHistory(ctx, tx, cmd, existing, action, StatePending, nextState); err != nil {
		return Reservation{}, err
	}
	return existing, nil
}

func (s *Service) writeTransitionHistory(ctx context.Context, tx pgx.Tx, cmd TransitionCommand, rec Reservation, action, previous, next string) error {
	return s.history(ctx, tx, audit.HistoryRecord{
		Target:               rec.Reference,
		TargetRevision:       rec.Revision,
		Action:               action,
		Actor:                cmd.Actor,
		Office:               officeOr(cmd.Office, rec.Office),
		Outcome:              outcomeSuccess,
		PreviousState:        previous,
		NextState:            next,
		ChangedFields:        []string{"state"},
		Reason:               cmd.Reason,
		Purpose:              purposeDuplicate,
		Channel:              channelService,
		CorrelationReference: cmd.RequestID,
	})
}
