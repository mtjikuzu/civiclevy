package registration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/external"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	fieldCompanyNumber        = "company_number"
	fieldIncorporationCountry = "incorporation_country"
	fieldOwnershipDigest      = "ownership_digest"
	ownershipProvider         = "ownership"
	telecomProvider           = "telecom"
	utilityProvider           = "utility"
	civil                     = "civil"
	company                   = "company"
	bank                      = "bank"
	verificationAction        = "registration_verification"
	passed                    = CheckOutcomePassed
	failed                    = CheckOutcomeFailed
	missingEvidence           = CheckOutcomeMissingEvidence
	blocked                   = CheckOutcomeBlocked
	inapplicable              = CheckOutcomeInapplicable
	pendingCheck              = CheckOutcomePending
	reasonMalformed           = "malformed_reply"
	reasonMismatch            = "mismatch"
	reasonTimeout             = CheckOutcomeTimeout
	fieldCycle                = "cycle"
	fieldAttempt              = "attempt"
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

func (s *Service) checksFor(app Application) []verification {
	p := app.Profile
	personProfile, companyProfile := p, p
	if app.priorProfile != nil {
		personProfile.GivenNames = app.priorProfile.GivenNames
		personProfile.FamilyName = app.priorProfile.FamilyName
		companyProfile.RegisteredName = app.priorProfile.RegisteredName
	}
	proof := ""
	if p.Evidence != nil {
		proof = stringValue(p.Evidence.Reference)
	}
	person := verification{recipient: civil, purpose: "verify individual", required: app.Kind == duplicate.KindIndividual && !p.VerifiedEID()}
	if id := personProfile.Identity; id != nil && personProfile.GivenNames != nil && personProfile.FamilyName != nil {
		person.fields = map[string]string{
			"issuer": stringValue(id.IssuingCountry), "document_kind": stringValue(id.DocumentKind),
			"document_number": stringValue(id.DocumentNumber), "official_name": joinName(personProfile.GivenNames, personProfile.FamilyName), "birth_date": stringValue(personProfile.BirthDate),
		}
	}
	org := verification{recipient: company, purpose: "verify organisation", required: app.Kind == duplicate.KindOrganisation && (p.CompanyNumber != nil || party.RequiresCompanyNumber(p, s.pack)), fields: map[string]string{
		fieldIncorporationCountry: stringValue(companyProfile.IncorporationCountry), fieldCompanyNumber: stringValue(companyProfile.CompanyNumber),
		"registered_name": stringValue(companyProfile.RegisteredName), "incorporation_date": stringValue(companyProfile.IncorporationDate),
	}}
	account := verification{recipient: bank, purpose: "validate ownership", required: (app.Purpose != purposeLight && app.Purpose != party.PurposeDigitalVAT) || p.BankReference != nil,
		fields: map[string]string{"bank_token": stringValue(p.BankReference), "subject_evidence_token": proof}}
	// Proof is required locally but is not authorised for civil/company dispatch.
	person.proof, org.proof = proof, proof
	if proof == "" {
		person.fields, org.fields = nil, nil
	}
	checks := []verification{person, org, account}
	// Only full registrations and conversions collect the extended checks.
	if app.Purpose != purposeFull && app.Purpose != party.PurposeConversion {
		return checks
	}
	return append(checks, s.extendedChecks(p)...)
}

// The register compares a digest of the submitted declaration. Names,
// identifiers and the locally encrypted snapshot stay inside the service.
func declarationDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *Service) extendedChecks(p party.Profile) []verification {
	var checks []verification
	if len(p.OwnershipCipher) > 0 && p.CompanyNumber != nil {
		check := verification{recipient: ownershipProvider, purpose: "verify ownership", required: true}
		if raw, err := s.protectedKey.Open(p.OwnershipCipher); err == nil {
			check.fields = map[string]string{
				fieldCompanyNumber:        stringValue(p.CompanyNumber),
				fieldIncorporationCountry: stringValue(p.IncorporationCountry),
				fieldOwnershipDigest:      declarationDigest(raw),
			}
		}
		checks = append(checks, check)
	}
	if p.Contact != nil && p.Contact.Phone != nil {
		checks = append(checks, verification{recipient: telecomProvider, purpose: "verify phone", required: true,
			fields: map[string]string{channelPhone: *p.Contact.Phone}})
	}
	if a, ok := physicalAddress(p); ok {
		checks = append(checks, verification{recipient: utilityProvider, purpose: "verify physical address", required: true,
			fields: map[string]string{"country": stringValue(a.Country), "locality": stringValue(a.Locality), "first_line": stringValue(a.FirstLine)}})
	}
	return checks
}

type checkReply struct {
	outcome  string
	reason   string
	evidence string
	basis    string
}

func checkPrecondition(check verification) (checkReply, bool) {
	if !check.required {
		return checkReply{outcome: inapplicable}, true
	}
	if len(check.fields) == 0 {
		return checkReply{outcome: missingEvidence, reason: "missing_evidence"}, true
	}
	for _, v := range check.fields {
		if strings.TrimSpace(v) == "" {
			return checkReply{outcome: missingEvidence, reason: "missing_evidence"}, true
		}
	}
	return checkReply{}, false
}

func (s *Service) instrumentFor(check verification) string {
	for _, g := range s.pack.Grants {
		if g.Recipient == check.recipient && g.Purpose == check.purpose {
			return g.Instrument
		}
	}
	return ""
}

func classifyDispatchError(err error, basis string) checkReply {
	var denied *external.Denied
	if errors.As(err, &denied) {
		return checkReply{outcome: blocked, reason: denied.Reason, basis: basis}
	}
	switch {
	case errors.Is(err, ErrCheckPending):
		return checkReply{outcome: pendingCheck, reason: "pending", basis: basis}
	case errors.Is(err, ErrProviderTimeout):
		return checkReply{outcome: CheckOutcomeTimeout, reason: reasonTimeout, basis: basis}
	case errors.Is(err, ErrMalformedCheckReply):
		return checkReply{outcome: CheckOutcomeMalformed, reason: reasonMalformed, basis: basis}
	default:
		return checkReply{outcome: CheckOutcomeUnavailable, reason: "unavailable", basis: basis}
	}
}

func interpretReceiver(receiver simulation, check verification, basis string) checkReply {
	outcome := receiver.outcome
	switch outcome {
	case passed, failed, blocked, inapplicable, missingEvidence:
	default:
		return checkReply{outcome: CheckOutcomeMalformed, reason: reasonMalformed, basis: basis}
	}
	reply := checkReply{outcome: outcome, basis: basis}
	if outcome == passed {
		// Compare the registry's evidence token locally, never as an extra outbound field.
		if receiver.proof != check.proof {
			return checkReply{outcome: failed, reason: reasonMismatch, basis: basis}
		}
		reply.evidence = receiver.proof
	}
	if outcome == failed {
		reply.reason = reasonMismatch
	}
	if outcome == blocked {
		reply.reason = "blocked"
	}
	return reply
}

func (s *Service) dispatchCheck(ctx context.Context, check verification, req CheckRequest) checkReply {
	if reply, done := checkPrecondition(check); done {
		return reply
	}
	r := external.Request{Actor: req.Actor, Office: req.Office, Correlation: req.RequestID,
		Recipient: check.recipient, Purpose: check.purpose, Fields: check.fields, Instrument: s.instrumentFor(check)}
	basis := s.checkBasis(check)
	receiver := s.simulations[check.recipient]
	d := external.NewDispatcher(s.store, s.clock, func() *countrypack.Pack { return s.pack }, map[string]external.Receiver{check.recipient: &receiver})
	if err := d.Dispatch(ctx, r); err != nil {
		return classifyDispatchError(err, basis)
	}
	return interpretReceiver(receiver, check, basis)
}

func (s *Service) verifyRevision(ctx context.Context, tx pgx.Tx, app Application, req CheckRequest, gate CheckResult) (CheckResult, error) {
	if app.State == StateDraft {
		return s.startSubmissionChecks(ctx, tx, app, req, gate)
	}
	// Resolution and approval consume the frozen current attempts; never redispatch.
	return s.applyStoredVerification(ctx, tx, app, gate)
}
