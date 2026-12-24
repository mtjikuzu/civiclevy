package registration

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

type tierRoutePlan struct {
	tier               int
	rule               string
	driverFields       []string
	fieldTiers         map[string]int
	changedFields      []string
	oneTimeVerified    bool
	registryOutcome    string
	registryHold       bool
	stepUpReference    string
	evidenceReferences []string
	bankDetailsChanged bool
}

func (s *Service) planAmendmentTier(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, app Application, req SubmitRequest) (tierRoutePlan, error) {
	base, found, err := loadPartyProfile(ctx, tx, app.Party, app.PriorPartyRevision)
	if err != nil {
		return tierRoutePlan{}, err
	}
	if !found {
		return tierRoutePlan{}, fmt.Errorf("party profile missing for %s revision %d", app.Party, app.PriorPartyRevision)
	}
	paths, err := s.amendmentPaths(ctx, tx, base, app)
	if err != nil {
		return tierRoutePlan{}, err
	}
	tier, drivers, fieldTiers := s.classifyAmendmentChanges(base, app.Profile, paths)
	plan := tierRoutePlan{
		tier:               tier,
		rule:               tierRule(tier),
		driverFields:       drivers,
		fieldTiers:         fieldTiers,
		changedFields:      paths,
		bankDetailsChanged: containsPath(paths, bankReferencePath),
	}
	switch tier {
	case countrypack.ChangeTierLow:
		return s.planTierOne(ctx, actor, app, req, plan)
	case countrypack.ChangeTierMedium:
		return s.planTierTwo(ctx, actor, requestID, app, plan)
	case countrypack.ChangeTierHigh:
		return s.planTierThree(ctx, actor, app, req, plan)
	default:
		return plan, nil
	}
}

func (s *Service) amendmentPaths(ctx context.Context, tx pgx.Tx, base party.Profile, app Application) ([]string, error) {
	// Recheck at approval because registrations can change after submission.
	if base.BankReference != nil && strings.TrimSpace(stringValue(app.Profile.BankReference)) == "" {
		active, err := hasActiveRefundType(ctx, tx, app.Party, s.pack.Taxes.RefundTypes)
		if err != nil {
			return nil, err
		}
		if active {
			return nil, refuse(app.Reference, app.Office,
				domain.NewConflict(domain.ReasonBankAccountInUse, "/profile/bank_reference", "an active tax registration uses this bank reference"))
		}
	}
	changes, err := diffProfileValues(base, app.Profile)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(changes))
	for _, change := range changes {
		path := change.FieldPath
		if path == ownershipPath {
			path, err = s.ownershipChangePath(ctx, tx, app)
			if err != nil {
				return nil, err
			}
		}
		paths = append(paths, path)
	}
	if len(app.Selections) > 0 {
		paths = append(paths, "/profile/tax_types")
	}
	return paths, nil
}

// classifyAmendmentChanges applies the pack tier table to changed paths. A
// change confined to a postal address is a Tier 1 postal preference change,
// even though the pack classifies physical addresses at Tier 2.
func (s *Service) classifyAmendmentChanges(base, proposed party.Profile, paths []string) (int, []string, map[string]int) {
	tier, drivers, fieldTiers := s.pack.EffectiveChangeTier(paths)
	adjusted := false
	tiers := make(map[string]int, len(paths))
	for _, path := range paths {
		value := fieldTiers[path]
		if postalAddressPath(base, proposed, path) {
			value = countrypack.ChangeTierLow
			adjusted = true
		}
		tiers[path] = value
	}
	if !adjusted {
		return tier, drivers, fieldTiers
	}
	effective := countrypack.ChangeTierNone
	for _, value := range tiers {
		if value > effective {
			effective = value
		}
	}
	drivers = make([]string, 0)
	for path, value := range tiers {
		if value == effective {
			drivers = append(drivers, path)
		}
	}
	sort.Strings(drivers)
	return effective, drivers, tiers
}

func postalAddressPath(base, proposed party.Profile, path string) bool {
	const prefix = "/profile/addresses/"
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	rest := strings.TrimPrefix(path, prefix)
	indexText, _, _ := strings.Cut(rest, "/")
	index, err := strconv.Atoi(indexText)
	if err != nil || index < 0 {
		return false
	}
	for _, addresses := range [][]party.Address{base.Addresses, proposed.Addresses} {
		if index < len(addresses) && addresses[index].Use != nil && *addresses[index].Use == "postal" {
			return true
		}
	}
	return false
}

func containsPath(paths []string, want string) bool {
	for _, path := range paths {
		if path == want {
			return true
		}
	}
	return false
}

func (s *Service) planTierOne(ctx context.Context, actor auth.Principal, app Application,
	req SubmitRequest, plan tierRoutePlan) (tierRoutePlan, error) {
	if app.Owner == "" || string(actor.ID) != app.Owner {
		return tierRoutePlan{}, refuse(app.Reference, app.Office,
			domain.NewError(domain.CodeForbidden, "tier 1 verification requires the owner"))
	}
	if strings.TrimSpace(req.OneTimeCode) == "" {
		return tierRoutePlan{}, refuse(app.Reference, app.Office, validationError(issueList{{
			Pointer: pointerOneTimeCode, Reason: reasonMissing, Detail: "one-time code is required",
		}}))
	}
	if err := s.oneTimeCode.Verify(ctx, actor.ID, tierOneRecipient(app.Profile), req.OneTimeCode); err != nil {
		return tierRoutePlan{}, refuse(app.Reference, app.Office, validationError(issueList{{
			Pointer: pointerOneTimeCode, Reason: reasonInvalidValue, Detail: "one-time code verification failed",
		}}))
	}
	plan.oneTimeVerified = true
	return plan, nil
}

func tierOneRecipient(profile party.Profile) string {
	if phone := contactValue(profile, channelPhone); phone != "" {
		return phone
	}
	if email := contactValue(profile, channelEmail); email != "" {
		return email
	}
	return ""
}

func (s *Service) planTierTwo(ctx context.Context, actor auth.Principal, requestID string,
	app Application, plan tierRoutePlan) (tierRoutePlan, error) {
	check := verification{
		recipient: registryProvider,
		purpose:   registryPurpose,
		required:  true,
		fields: map[string]string{
			registryFieldPaths: strings.Join(plan.changedFields, ","),
			"revision":         strconv.Itoa(app.Revision),
		},
	}
	packVersion := app.PackVersion
	if packVersion == "" {
		packVersion = s.pack.Edition
	}
	reply := s.dispatchCheck(ctx, check, CheckRequest{
		Application: app.Reference, Revision: app.Revision, PackVersion: packVersion,
		Actor: actor.ID, Office: app.Office, RequestID: requestID,
	})
	plan.registryOutcome = reply.outcome
	if reply.outcome == CheckOutcomePassed {
		return plan, nil
	}
	// Failed, inconclusive, errored, unknown and non-definitive results never
	// auto-apply. They stay pending and route the change to independent review;
	// an inconclusive provider result remains on hold until review clears it.
	plan.registryHold = reply.outcome != CheckOutcomeFailed
	return plan, nil
}

func tierTwoAutomatedMatch(route TierRouting) bool {
	if route.Tier != countrypack.ChangeTierMedium || route.RegistryCheckOutcome != CheckOutcomePassed {
		return false
	}
	for _, tier := range route.FieldTiers {
		if tier > countrypack.ChangeTierMedium {
			return false
		}
	}
	return true
}

func (s *Service) planTierThree(ctx context.Context, actor auth.Principal, app Application,
	req SubmitRequest, plan tierRoutePlan) (tierRoutePlan, error) {
	if proof := strings.TrimSpace(req.StepUpProof); proof != "" {
		reference, err := s.stepUp.VerifyStepUp(ctx, actor.ID, proof)
		if err != nil {
			return tierRoutePlan{}, refuse(app.Reference, app.Office, validationError(issueList{{
				Pointer: "/step_up_proof", Reason: reasonInvalidValue, Detail: "step-up proof is invalid",
			}}))
		}
		plan.stepUpReference = strings.TrimSpace(reference)
	}
	if len(req.EvidenceReferences) > 0 {
		evidence := normalizeEvidenceReferences(req.EvidenceReferences)
		if len(evidence) == 0 {
			return tierRoutePlan{}, refuse(app.Reference, app.Office, validationError(issueList{{
				Pointer: evidenceReferencesPointer, Reason: reasonInvalidValue, Detail: blankReviewEvidenceDetail,
			}}))
		}
		plan.evidenceReferences = evidence
	}
	return plan, nil
}

// checkAmendmentChanges refuses empty submissions before reserving the taxpayer
// and reports whether only Tier 1 emergency contact fields changed.
func (s *Service) checkAmendmentChanges(ctx context.Context, tx pgx.Tx, app *Application, now time.Time) (bool, error) {
	if app.Purpose != PurposeProfileAmendment {
		return false, nil
	}
	base, found, err := loadPartyProfile(ctx, tx, app.Party, app.PriorPartyRevision)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	if err := s.checkYearEnd(ctx, tx, app, base, resolveEffectiveDate("", now, s.pack)); err != nil {
		return false, err
	}
	changes, err := diffProfileValues(base, app.Profile)
	if err != nil {
		return false, err
	}
	if len(changes) == 0 {
		// A returned request can still hold its earlier reservation.
		if err := s.releaseMaintenanceReservation(ctx, tx, *app); err != nil {
			return false, err
		}
		return false, refuse(app.Reference, app.Office, validationError(issueList{{
			Pointer: "/profile", Reason: "unchanged", Detail: "profile unchanged for amendment " + app.Reference,
		}}))
	}
	paths := make([]string, 0, len(changes))
	for _, change := range changes {
		if change.FieldPath != contactPhonePath && change.FieldPath != contactEmailPath {
			return false, nil
		}
		paths = append(paths, change.FieldPath)
	}
	tier, _, _ := s.pack.EffectiveChangeTier(paths)
	return tier == countrypack.ChangeTierLow, nil
}

func (s *Service) recordAmendmentTier(ctx context.Context, tx pgx.Tx, app Application,
	plan tierRoutePlan, now time.Time) (TierRouting, error) {
	route := TierRouting{
		Reference:            tierRouteReference(),
		Tier:                 plan.tier,
		Rule:                 plan.rule,
		DriverFields:         plan.driverFields,
		FieldTiers:           plan.fieldTiers,
		PackVersion:          s.pack.Edition,
		OneTimeVerified:      plan.oneTimeVerified,
		RegistryCheckOutcome: plan.registryOutcome,
		StepUpReference:      plan.stepUpReference,
		EvidenceReferences:   plan.evidenceReferences,
		BankDetailsChanged:   plan.bankDetailsChanged,
		RoutedAt:             now,
	}
	if plan.tier == 3 && plan.bankDetailsChanged {
		held, err := s.holdPendingRefunds(ctx, tx, app.Party, now)
		if err != nil {
			return TierRouting{}, err
		}
		route.RefundsHeld = held
	}
	if err := insertTierRoute(ctx, tx, app, route); err != nil {
		return TierRouting{}, err
	}
	return route, nil
}

func (s *Service) holdPendingRefunds(ctx context.Context, tx pgx.Tx, partyRef string, now time.Time) (int, error) {
	taxpayer, found, err := loadTaxpayerByParty(ctx, tx, partyRef)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, fmt.Errorf("taxpayer missing for party %s", partyRef)
	}
	return flagPendingRefundsForHold(ctx, tx, taxpayer.Reference, now)
}

func (s *Service) enforceAmendmentTierGate(ctx context.Context, tx pgx.Tx, app Application,
	completion completionContext) (TierRouting, error) {
	route, found, err := loadTierRoute(ctx, tx, app.Reference, app.Revision)
	if err != nil {
		return TierRouting{}, err
	}
	if !found {
		return TierRouting{}, refuse(app.Reference, app.Office,
			domain.NewConflict(domain.ReasonTierRouteMissing, pointerTierRoute, "amendment tier route is missing"))
	}
	base, found, err := loadPartyProfile(ctx, tx, app.Party, app.PriorPartyRevision)
	if err != nil {
		return TierRouting{}, err
	}
	if !found {
		return TierRouting{}, fmt.Errorf("party profile missing for %s revision %d", app.Party, app.PriorPartyRevision)
	}
	paths, err := s.amendmentPaths(ctx, tx, base, app)
	if err != nil {
		return TierRouting{}, err
	}
	effective, _, _ := s.classifyAmendmentChanges(base, app.Profile, paths)
	if effective != route.Tier {
		return TierRouting{}, refuse(app.Reference, app.Office,
			domain.NewConflict(domain.ReasonTierRouteMismatch, pointerTierRoute, "amendment tier route does not match current changes"))
	}
	return s.enforceTierRequirements(ctx, tx, app, completion.actor, route, completion, completion.now)
}

func (s *Service) enforceTierRequirements(ctx context.Context, tx pgx.Tx, app Application,
	actor domain.PrincipalID, route TierRouting, completion completionContext, now time.Time) (TierRouting, error) {
	switch route.Tier {
	case 1:
		return route, enforceTierOneRequirements(app, route)
	case 2:
		return s.enforceTierTwoRequirements(ctx, tx, app, actor, route, completion, now)
	case 3:
		return route, s.enforceTierThreeRequirements(ctx, tx, app, actor, route, now)
	default:
		return route, nil
	}
}

func enforceTierOneRequirements(app Application, route TierRouting) error {
	if !route.OneTimeVerified {
		return refuse(app.Reference, app.Office,
			domain.NewConflict(domain.ReasonOneTimeCodeInvalid, pointerOneTimeCode, "tier 1 requires a verified one-time code"))
	}
	return nil
}

func (s *Service) enforceTierTwoRequirements(ctx context.Context, tx pgx.Tx, app Application,
	actor domain.PrincipalID, route TierRouting, completion completionContext, now time.Time) (TierRouting, error) {
	if route.ClearanceSource != "" {
		return route, refuse(app.Reference, app.Office,
			domain.NewConflict(domain.ReasonTierAlreadyCleared, pointerTierRoute, "tier 2 change has already been cleared"))
	}
	switch completion.clearanceSource {
	case ClearanceSourceAutomatedMatch:
		return s.clearTierTwoAutomatedMatch(ctx, tx, app, route, now)
	case ClearanceSourceIndependentReview:
		return s.clearTierTwoIndependentReview(ctx, tx, app, actor, route, completion, now)
	default:
		if route.RegistryCheckOutcome != CheckOutcomePassed {
			return route, refuse(app.Reference, app.Office,
				domain.NewConflict(domain.ReasonIndependentReviewRequired, pointerTierRoute, "tier 2 change requires independent review with documentary evidence"))
		}
		if err := s.requireIndependentApproval(ctx, tx, app, actor); err != nil {
			return route, err
		}
		return route, nil
	}
}

func (s *Service) clearTierTwoAutomatedMatch(ctx context.Context, tx pgx.Tx, app Application,
	route TierRouting, now time.Time,
) (TierRouting, error) {
	if !tierTwoAutomatedMatch(route) {
		return route, refuse(app.Reference, app.Office,
			domain.NewConflict(domain.ReasonAutomatedMatchNotAllowed, pointerTierRoute, "tier 2 automated match cannot clear a higher-tier change set"))
	}
	cleared, err := markTierRouteCleared(ctx, tx, tierRouteClearInput{
		app: app, source: ClearanceSourceAutomatedMatch, actor: string(automatedMatchActor), now: now,
	})
	if err != nil {
		return route, err
	}
	if !cleared {
		return route, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "amendment tier route changed concurrently"))
	}
	route.ClearanceSource = ClearanceSourceAutomatedMatch
	route.ClearedBy = string(automatedMatchActor)
	route.ClearedAt = &now
	return route, nil
}

func (s *Service) clearTierTwoIndependentReview(ctx context.Context, tx pgx.Tx, app Application,
	actor domain.PrincipalID, route TierRouting, completion completionContext, now time.Time,
) (TierRouting, error) {
	if err := s.requireIndependentApproval(ctx, tx, app, actor); err != nil {
		return route, err
	}
	if completion.reviewer == "" || len(completion.reviewEvidence) == 0 {
		return route, refuse(app.Reference, app.Office, validationError(issueList{{
			Pointer: evidenceReferencesPointer, Reason: reasonMissing,
			Detail: missingReviewEvidenceDetail,
		}}))
	}
	cleared, err := markTierRouteCleared(ctx, tx, tierRouteClearInput{
		app: app, source: ClearanceSourceIndependentReview, actor: completion.reviewer,
		reviewer: completion.reviewer, evidence: completion.reviewEvidence, now: now,
	})
	if err != nil {
		return route, err
	}
	if !cleared {
		return route, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "amendment tier route changed concurrently"))
	}
	route.ClearanceSource = ClearanceSourceIndependentReview
	route.ClearedBy = completion.reviewer
	route.Reviewer = completion.reviewer
	route.ReviewEvidence = append([]string(nil), completion.reviewEvidence...)
	route.EvidenceReferences = append([]string(nil), completion.reviewEvidence...)
	route.ClearedAt = &now
	return route, nil
}

func (s *Service) enforceTierThreeRequirements(ctx context.Context, tx pgx.Tx, app Application,
	actor domain.PrincipalID, route TierRouting, _ time.Time) error {
	if route.StepUpReference == "" {
		return refuse(app.Reference, app.Office,
			domain.NewConflict(domain.ReasonStepUpRequired, "/step_up", "tier 3 requires step-up authentication"))
	}
	if len(route.EvidenceReferences) == 0 {
		return refuse(app.Reference, app.Office,
			domain.NewConflict(domain.ReasonSupportingEvidenceRequired, "/evidence_references", "tier 3 requires supporting evidence"))
	}
	if route.BankDetailsChanged {
		outcome, found, err := latestVerificationOutcome(ctx, tx, app.Reference, app.Revision, bank)
		if err != nil {
			return err
		}
		if !found || outcome != CheckOutcomePassed {
			return refuse(app.Reference, app.Office,
				domain.NewConflict(domain.ReasonBankVerificationRequired, "/bank_verification", "tier 3 requires passed bank verification"))
		}
	}
	return s.requireIndependentApproval(ctx, tx, app, actor)
}

func (s *Service) requireIndependentApproval(ctx context.Context, tx pgx.Tx, app Application,
	actor domain.PrincipalID) error {
	if actor == "" || string(actor) == app.Owner || string(actor) == app.Maker {
		return refuse(app.Reference, app.Office, domain.ErrForbidden)
	}
	contributors, err := loadContributors(ctx, tx, app.Reference)
	if err != nil {
		return err
	}
	if err := auth.CheckSeparation(actor, contributors); err != nil {
		return refuse(app.Reference, app.Office, err)
	}
	return nil
}

func (s *Service) autoCommitTierOne(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, app Application, now time.Time, storedState string) (result, error) {
	return s.completeAmendmentFromState(ctx, tx, app, completionContext{actor: actor.ID, reason: "verified one-time code", now: now, requestID: requestID, storedState: storedState})
}

func (s *Service) maybeAutoClearTierTwo(ctx context.Context, tx pgx.Tx, _ auth.Principal,
	requestID string, res result, now time.Time, storedState string) (result, error) {
	if len(res.app.Holds) > 0 {
		return res, nil
	}
	route, found, err := loadTierRoute(ctx, tx, res.app.Reference, res.app.Revision)
	if err != nil {
		return result{}, err
	}
	if !found || !tierTwoAutomatedMatch(route) || route.ClearanceSource != "" {
		return res, nil
	}
	return s.completeAmendmentWithConfirmation(ctx, tx, res.app, completionContext{
		actor:           automatedMatchActor,
		reason:          actionCheckPassed,
		now:             now,
		requestID:       requestID,
		storedState:     storedState,
		clearanceSource: ClearanceSourceAutomatedMatch,
	})
}

func parseTierTwoReviewEvidence(req ApproveRequest) ([]string, error) {
	raw := make([]string, 0, len(req.EvidenceReferences)+1)
	raw = append(raw, req.EvidenceReferences...)
	if strings.TrimSpace(req.EvidenceReference) != "" {
		raw = append(raw, req.EvidenceReference)
	}
	if len(raw) == 0 {
		return nil, validationError(issueList{{
			Pointer: evidenceReferencesPointer, Reason: reasonMissing,
			Detail: missingReviewEvidenceDetail,
		}})
	}
	for _, value := range raw {
		if strings.TrimSpace(value) == "" {
			return nil, validationError(issueList{{
				Pointer: evidenceReferencesPointer, Reason: "blank",
				Detail: blankReviewEvidenceDetail,
			}})
		}
	}
	evidence := normalizeEvidenceReferences(raw)
	if len(evidence) == 0 {
		return nil, validationError(issueList{{
			Pointer: evidenceReferencesPointer, Reason: reasonMissing,
			Detail: missingReviewEvidenceDetail,
		}})
	}
	return evidence, nil
}

func tierClearanceMetadata(app Application, route TierRouting, completion completionContext) map[string]any {
	if completion.clearanceSource == "" {
		return nil
	}
	metadata := map[string]any{
		"application":            app.Reference,
		"application_revision":   app.Revision,
		"tier":                   route.Tier,
		"clearing_source":        completion.clearanceSource,
		"registry_check_outcome": route.RegistryCheckOutcome,
	}
	if completion.reviewer != "" {
		metadata["reviewer"] = completion.reviewer
	}
	if len(completion.reviewEvidence) > 0 {
		metadata["evidence_references"] = completion.reviewEvidence
	}
	return metadata
}

func (s *Service) writeTierClearanceHistory(ctx context.Context, tx pgx.Tx, app Application,
	route TierRouting, completion completionContext) error {
	if completion.clearanceSource == "" {
		return nil
	}
	metadata := tierClearanceMetadata(app, route, completion)
	channel := channelStaff
	if completion.clearanceSource == ClearanceSourceAutomatedMatch {
		channel = channelService
	}
	return s.writeHistoryMetadata(ctx, tx, historyInput{target: app.Reference, revision: app.Revision, action: ActionTierCleared, actor: completion.actor, office: app.Office, previous: "", next: "", changed: []string{"clearance_source"}, reason: completion.reason, purpose: purposeDecision, channel: channel, requestID: completion.requestID, metadata: metadata})
}

func (s *Service) dispatchTierOneContactAlerts(ctx context.Context, tx pgx.Tx, app Application,
	prior party.Profile, route TierRouting, now time.Time) error {
	if route.Tier != 1 {
		return nil
	}
	paths := make([]string, 0, len(route.FieldTiers))
	for path := range route.FieldTiers {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, change := range contactChanges(prior, app.Profile, paths) {
		for _, side := range []struct {
			name, recipient string
		}{{alertSideOld, change.before}, {alertSideNew, change.after}} {
			if side.recipient == "" {
				continue
			}
			alert := ContactAlert{
				Reference:           alertReference(),
				Application:         app.Reference,
				ApplicationRevision: app.Revision,
				Party:               app.Party,
				FieldPath:           change.fieldPath,
				Channel:             change.channel,
				Recipient:           side.recipient,
				Side:                side.name,
				State:               alertDispatched,
				DispatchedAt:        now,
			}
			if err := insertContactAlert(ctx, tx, alert); err != nil {
				return err
			}
		}
	}
	recipient, channel := ownerConfirmationRecipient(app.Profile)
	if recipient == "" {
		return nil
	}
	for _, fieldPath := range ownerConfirmationPaths(paths) {
		alert := ContactAlert{
			Reference:           alertReference(),
			Application:         app.Reference,
			ApplicationRevision: app.Revision,
			Party:               app.Party,
			FieldPath:           fieldPath,
			Channel:             channel,
			Recipient:           recipient,
			Side:                alertSideNew,
			State:               alertDispatched,
			DispatchedAt:        now,
		}
		if err := insertContactAlert(ctx, tx, alert); err != nil {
			return err
		}
	}
	return nil
}

func ownerConfirmationRecipient(profile party.Profile) (string, string) {
	if email := contactValue(profile, channelEmail); email != "" {
		return email, channelEmail
	}
	if phone := contactValue(profile, channelPhone); phone != "" {
		return phone, channelPhone
	}
	return "", ""
}

func ownerConfirmationPaths(paths []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0)
	for _, path := range paths {
		if path == contactPhonePath || path == contactEmailPath {
			continue
		}
		key := path
		const addressPrefix = "/profile/addresses/"
		if strings.HasPrefix(path, addressPrefix) {
			rest := strings.TrimPrefix(path, addressPrefix)
			if index, _, ok := strings.Cut(rest, "/"); ok && index != "" {
				key = addressPrefix + index
			}
		}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func (s *Service) amendmentReviewHolds(holds []string, plan tierRoutePlan) []string {
	if s.pack.RequiresLegalReferral(plan.fieldTiers) {
		holds = addHold(holds, holdOpinionRequired)
	}
	if plan.registryHold {
		holds = append(holds, holdRegistryInconclusive)
	}
	return holds
}

// queueAmendmentDecision deliberately omits free-text reasons and profile fields.
func queueAmendmentDecision(ctx context.Context, tx pgx.Tx, in decisionInput) error {
	switch in.action {
	case DecisionApproved, DecisionReturned, DecisionRejected:
	default:
		return nil
	}
	app := in.app
	route, found, err := loadApprovalTierRoute(ctx, tx, app)
	if err != nil || !found {
		return err
	}
	if route.Tier != countrypack.ChangeTierMedium && route.Tier != countrypack.ChangeTierHigh {
		return nil
	}
	// Assisted drafts belong to the walk-in workflow and can lack an owner.
	target, found, err := loadPartyByReference(ctx, tx, app.Party, false)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("missing party for amendment %s", app.Reference)
	}
	_, err = outbox.AppendOwnerNotice(ctx, tx, outbox.OwnerNotice{
		Request: app.Reference, Owner: target.Owner, Revision: app.Revision,
		TargetKind: PurposeProfileAmendment, Purpose: app.Purpose,
		Kind: outbox.ActionAmendmentDecision, Outcome: in.action, NextState: in.action,
		Reference: strconv.Itoa(app.Revision), Time: in.now,
	})
	return err
}
