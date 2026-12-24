package registration

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// AccreditationView is the stored exemption state exposed on the profile view.
type AccreditationView struct {
	Revision        int        `json:"revision"`
	Reference       string     `json:"reference"`
	Subtype         string     `json:"subtype"`
	AccreditationNo string     `json:"accreditation_number"`
	ExemptionScope  string     `json:"exemption_scope"`
	ValidStart      string     `json:"valid_start"`
	ValidEnd        string     `json:"valid_end"`
	State           string     `json:"state"`
	SuspendedAt     *time.Time `json:"suspended_at,omitempty"`
}

func accreditationReference() string {
	return "accred-" + strings.ToLower(rand.Text())
}

// applyApprovalAccreditation stores the dated accreditation of an approved
// profile and suppresses every pack-exempt filing signal while it is valid.
func (s *Service) applyApprovalAccreditation(ctx context.Context, tx pgx.Tx, app Application,
	taxpayer TINRecord, now time.Time) error {
	number, validFrom, validUntil, scope := profileAccreditation(app.Profile)
	if strings.TrimSpace(number) == "" || validFrom == "" || validUntil == "" || scope == "" {
		return nil
	}
	if app.Profile.Subtype == nil {
		return refuse(app.Reference, app.Office, domain.NewError(domain.CodeInvalid, "accreditation requires a configured subtype"))
	}
	policy, found := s.pack.FindAccreditation(*app.Profile.Subtype)
	if !found {
		return refuse(app.Reference, app.Office, domain.NewError(domain.CodeInvalid, "subtype does not carry a pack exemption"))
	}
	record := accreditationRecord{
		Reference: accreditationReference(), Party: app.Party, Taxpayer: taxpayer.Reference,
		Subtype: *app.Profile.Subtype, AccreditationNo: strings.TrimSpace(number),
		ExemptionScope: strings.TrimSpace(scope), ValidStart: validFrom, ValidEnd: validUntil,
		State: accreditationStateActive,
	}
	if err := insertAccreditationExemption(ctx, tx, record, now); err != nil {
		return err
	}
	return suppressAccreditationSignals(ctx, tx, app.Party, record.Reference, policy.ExemptTaxTypes, now)
}

func suppressAccreditationSignals(ctx context.Context, tx pgx.Tx, partyRef, ref string, taxTypes []string, now time.Time) error {
	for _, taxType := range taxTypes {
		if err := upsertSuppressedFilingSignal(ctx, tx, partyRef, taxType, ref, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) completeApprovalAccreditation(ctx context.Context, tx pgx.Tx, app Application,
	taxpayer TINRecord, actor domain.PrincipalID, requestID string, now time.Time,
) error {
	if err := s.applyApprovalAccreditation(ctx, tx, app, taxpayer, now); err != nil {
		return err
	}
	return s.publishApprovalAccreditation(ctx, tx, app, taxpayer, actor, requestID)
}

// publishApprovalAccreditation emits the accreditation approval fact after
// the exemption row and filing signal were stored in the same transaction.
func (s *Service) publishApprovalAccreditation(ctx context.Context, tx pgx.Tx, app Application,
	taxpayer TINRecord, actor domain.PrincipalID, requestID string,
) error {
	number, validFrom, validUntil, scope := profileAccreditation(app.Profile)
	if strings.TrimSpace(number) == "" || validFrom == "" || validUntil == "" ||
		scope == "" || app.Profile.Subtype == nil {
		return nil
	}
	if _, found := s.pack.FindAccreditation(*app.Profile.Subtype); !found {
		return nil
	}
	revision := max(app.PriorPartyRevision+1, 1)
	return s.writeHistory(ctx, tx, historyInput{
		target: app.Party, revision: revision, action: ActionAccreditationApproved,
		actor: actor, office: app.Office, previous: accreditationNotStarted,
		next:    accreditationStateActive,
		changed: []string{fieldState, "filing_signal"},
		reason:  "accreditation_approved", purpose: purposeAccreditation,
		channel: channelStaff, requestID: requestID,
		taxpayerReference: taxpayer.Reference,
		taxType:           s.accreditationTaxType(*app.Profile.Subtype),
		effectiveDate:     validFrom,
		metadata: map[string]any{
			"accreditation_number": strings.TrimSpace(number),
			"exemption_scope":      strings.TrimSpace(scope),
			fieldPackVersion:       s.pack.Edition,
		},
	})
}

// monitorAccreditationExpiryTx suspends exemptions whose validity ended on or
// before the daily date and raises one officer review task per expired
// accreditation. Repeated runs converge on the same task and state.
func (s *Service) monitorAccreditationExpiryTx(ctx context.Context, tx pgx.Tx, actor, requestID, day string,
	now time.Time, result *DueWorkResult) error {
	due, err := loadDueAccreditationExpiries(ctx, tx, day)
	if err != nil {
		return err
	}
	for i := range due {
		if err := s.monitorAccreditationExpiryRecordTx(ctx, tx, actor, requestID, &due[i], now, result); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) monitorAccreditationExpiryRecordTx(ctx context.Context, tx pgx.Tx, actor, requestID string,
	a *accreditationRecord, now time.Time, result *DueWorkResult) error {
	updated, err := suspendAccreditationRow(ctx, tx, a.Reference, now)
	if err != nil {
		return err
	}
	if !updated {
		return nil
	}
	if err := revokeRefund(ctx, tx, a.Reference, a.ValidEnd, now); err != nil {
		return err
	}
	if err := restoreFilingSignalsForExemption(ctx, tx, a.Party, a.Reference, now); err != nil {
		return err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: a.Party, revision: a.PartyRevision, action: ActionAccreditationSuspension, actor: domain.PrincipalID(actor), office: fallbackOffice, previous: accreditationStateActive, next: accreditationStateSuspend, changed: []string{"state", "accreditation_exemption"}, reason: accreditationReason, purpose: purposeAccreditation, channel: channelService, requestID: requestID, taxpayerReference: a.Taxpayer, taxType: s.accreditationTaxType(a.Subtype), effectiveDate: a.ValidEnd}); err != nil {
		return err
	}
	deadline := now.Add(time.Duration(s.suspensionTaskSLADays()) * 24 * time.Hour)
	if err := s.recordSuspensionTask(ctx, tx, suspensionTaskRoute{
		ClearanceReference: "acc-expiry-" + a.Reference,
		CaseReference:      a.Reference,
		RetryKey:           "accreditation_expiry_review:" + a.Reference + ":" + a.ValidEnd,
		Destination:        AccreditationDestinationCaseOfficer,
		Action:             AccreditationTaskActionExpiryReview,
		EventType:          "accreditation.expiry_review",
		Deadline:           deadline,
		Now:                now,
	}); err != nil {
		return err
	}
	result.AccreditationExemptionsSuspended++
	result.AccreditationReviewTasksCreated++
	return nil
}

// Digital registration is the authority for these signals across profile revisions.
func (s *Service) digitalFilingSignals(p partyRecord) []FilingSignal {
	signals := make([]FilingSignal, 0, len(s.pack.Taxes.Types))
	for _, tax := range s.pack.Taxes.Types {
		state := FilingSignalSuppressed
		if tax.Code == countrypack.TaxTypeVAT {
			state = FilingSignalActive
		}
		signals = append(signals, FilingSignal{Party: p.Reference, TaxType: tax.Code, State: state, UpdatedAt: p.CreatedAt})
	}
	return signals
}
