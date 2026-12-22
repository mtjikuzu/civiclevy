package registration

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

func (a *Application) maskStaffRead(actor auth.Principal) {
	if a.Owner != "" && a.Owner == string(actor.ID) {
		return
	}
	a.Profile.MaskForStaff()
	for i := range a.Candidates {
		c := &a.Candidates[i]
		for j := range c.FieldScores {
			f := &c.FieldScores[j]
			f.ApplicationValue = maskScore(f.Field, f.ApplicationValue)
			f.CandidateValue = maskScore(f.Field, f.CandidateValue)
		}
		for j := range c.Comparison {
			f := &c.Comparison[j]
			f.ApplicationValue = protected.MaskField(f.Field, f.ApplicationValue)
			f.CandidateValue = protected.MaskField(f.Field, f.CandidateValue)
		}
	}
}

type revealRequest struct {
	Field   string `json:"field"`
	Purpose string `json:"purpose"`
}

// revealField is a standalone read. It neither returns the profile nor
// changes the projections of subsequent reads.
func (s *Service) revealField(ctx context.Context, actor auth.Principal, requestID, tin string, req revealRequest) (protected.Value, error) {
	req.Purpose = strings.TrimSpace(req.Purpose)
	tin = s.pack.TINRule().SearchTIN(tin)
	var result protected.Value
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		event := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetLookup}
		value, err := s.authorizedField(ctx, tx, actor, tin, req)
		if err != nil {
			return err
		}
		if value.party == "" {
			denied = domain.ErrNotFound
			event.reason = refusalReasonNotFound
			return s.recordReadDenied(ctx, tx, actor, event)
		}
		event.target = value.party
		event.purpose = req.Purpose
		event.reason = "reveal_" + req.Field
		result = value.data
		return s.recordRead(ctx, tx, actor, event)
	})
	if err != nil {
		return protected.Value{}, err
	}
	return result, denied
}

type disclosedField struct {
	party string
	data  protected.Value
}

func (s *Service) authorizedField(ctx context.Context, tx pgx.Tx, actor auth.Principal, tin string, req revealRequest) (disclosedField, error) {
	role, known := s.pack.RegistryAccess.Unmask[req.Field]
	if !known || req.Purpose == "" || actor.ID == "" || !actor.HasRole(auth.Role(role)) || !s.pack.TINRule().ValidTIN(tin) {
		return disclosedField{}, nil
	}
	info, _, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil || !found || !s.assignmentMatches(actor, info.Office, info.segment) {
		return disclosedField{}, err
	}
	profile, found, err := loadPartyProfile(ctx, tx, info.Reference, info.Revision)
	if err != nil || !found {
		return disclosedField{}, err
	}
	field := profileField(profile, info.DisplayName, req.Field)
	if field == "" {
		return disclosedField{}, nil
	}
	raw, err := json.Marshal(field)
	return disclosedField{party: info.Reference, data: protected.NewValue(raw)}, err
}

func profileField(p party.Profile, name, field string) string {
	switch field {
	case "identity":
		if p.Identity != nil {
			return stringValue(p.Identity.DocumentNumber)
		}
		return stringValue(p.CompanyNumber)
	case channelPhone:
		if p.Contact != nil {
			return stringValue(p.Contact.Phone)
		}
	case channelEmail:
		if p.Contact != nil {
			return stringValue(p.Contact.Email)
		}
	case "name":
		return name
	case "bank_reference":
		return stringValue(p.BankReference)
	}
	return ""
}

// Include unclassified records alongside the assigned segments.
func (s *Service) visibleSegments(actor auth.Principal) []string {
	segments := actor.Segments
	if segments == nil {
		segments = s.pack.RegistryAccess.RegionalSegments
	}
	return append([]string{""}, segments...)
}

func maskScore(field, value string) string {
	if strings.Contains(field, ":") {
		return protected.Name(value)
	}
	return protected.MaskField(field, value)
}
