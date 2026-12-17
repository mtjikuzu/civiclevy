package registration

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/external"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	civil              = "civil"
	company            = "company"
	bank               = "bank"
	verificationAction = "registration_verification"
	passed             = "passed"
	failed             = "failed"
	missingEvidence    = "missing_evidence"
	blocked            = "blocked"
	inapplicable       = "inapplicable"
)

// Missing verification inputs are holds, not malformed draft errors. Other
// completeness rules (including passport validity) still apply before entry.
func verificationInput(issue party.FieldIssue) bool {
	switch issue.Pointer {
	case "/profile/evidence/reference", "/profile/bank_reference",
		"/profile/given_names", "/profile/family_name", "/profile/birth_date",
		"/profile/identity/document_kind", "/profile/identity/document_number", "/profile/identity/issuing_country",
		"/profile/company_number", "/profile/registered_name", "/profile/incorporation_country", "/profile/incorporation_date":
		return true
	}
	return false
}

type verification struct {
	recipient, purpose string
	required           bool
	proof              string
	fields             map[string]string
}

func checksFor(app Application) []verification {
	p := app.Profile
	proof := ""
	if p.Evidence != nil {
		proof = stringValue(p.Evidence.Reference)
	}
	person := verification{recipient: civil, purpose: "verify individual", required: app.Kind == duplicate.KindIndividual}
	if id := p.Identity; id != nil && p.GivenNames != nil && p.FamilyName != nil {
		person.fields = map[string]string{
			"issuer": stringValue(id.IssuingCountry), "document_kind": stringValue(id.DocumentKind),
			"document_number": stringValue(id.DocumentNumber), "official_name": joinName(p.GivenNames, p.FamilyName), "birth_date": stringValue(p.BirthDate),
		}
	}
	org := verification{recipient: company, purpose: "verify organisation", required: app.Kind == duplicate.KindOrganisation, fields: map[string]string{
		"incorporation_country": stringValue(p.IncorporationCountry), "company_number": stringValue(p.CompanyNumber),
		"registered_name": stringValue(p.RegisteredName), "incorporation_date": stringValue(p.IncorporationDate),
	}}
	account := verification{recipient: bank, purpose: "validate ownership", required: app.Purpose != purposeLight || p.BankReference != nil,
		fields: map[string]string{"bank_token": stringValue(p.BankReference), "subject_evidence_token": proof}}
	// Proof is required locally but is not authorised for civil/company dispatch.
	person.proof, org.proof = proof, proof
	if proof == "" {
		person.fields, org.fields = nil, nil
	}
	return []verification{person, org, account}
}

func (s *Service) runCheck(ctx context.Context, check verification, req CheckRequest) (string, error) {
	if !check.required {
		return inapplicable, nil
	}
	if len(check.fields) == 0 {
		return missingEvidence, nil
	}
	for _, v := range check.fields {
		if strings.TrimSpace(v) == "" {
			return missingEvidence, nil
		}
	}
	r := external.Request{Actor: req.Actor, Office: req.Office, Correlation: req.RequestID, Recipient: check.recipient, Purpose: check.purpose, Fields: check.fields}
	for _, g := range s.pack.Grants {
		if g.Recipient == r.Recipient && g.Purpose == r.Purpose {
			r.Instrument = g.Instrument
			break
		}
	}
	receiver := s.simulations[check.recipient]
	d := external.NewDispatcher(s.store, s.clock, func() *countrypack.Pack { return s.pack }, map[string]external.Receiver{check.recipient: &receiver})
	if err := d.Dispatch(ctx, r); err != nil {
		var denied *external.Denied
		if errors.As(err, &denied) {
			return blocked, nil
		}
		return "", err
	}
	// Compare the registry's evidence token locally, never as an extra outbound field.
	if receiver.outcome == passed && receiver.proof != check.proof {
		return failed, nil
	}
	return receiver.outcome, nil
}

func (s *Service) verifyRevision(ctx context.Context, tx pgx.Tx, app Application, req CheckRequest, gate CheckResult) (CheckResult, error) {
	var recorded map[string]string
	if app.State != StateDraft {
		// Resolution and approval consume the frozen results; never redispatch.
		err := tx.QueryRow(ctx, `SELECT jsonb_object_agg(purpose,outcome) FROM history_record
			WHERE target=$1 AND target_revision=$2 AND action=$3`, app.Reference, app.Revision, verificationAction).Scan(&recorded)
		if err != nil {
			return CheckResult{}, err
		}
	}
	for _, check := range checksFor(app) {
		outcome := recorded[check.recipient]
		if app.State == StateDraft {
			var err error
			outcome, err = s.runCheck(ctx, check, req)
			if err != nil {
				return CheckResult{}, err
			}
			err = s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{Target: app.Reference, TargetRevision: app.Revision, Action: verificationAction,
				Actor: req.Actor, Office: req.Office, Outcome: outcome, Purpose: check.recipient, Channel: channelService, CorrelationReference: req.RequestID, BasisReference: req.PackVersion})
			if err != nil {
				return CheckResult{}, err
			}
		}
		if check.required && outcome != passed || !check.required && outcome != inapplicable {
			gate.Clear = false
			gate.Reasons = append(gate.Reasons, check.recipient+"_verification_pending")
		}
	}
	return gate, nil
}
