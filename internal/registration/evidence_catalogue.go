package registration

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// EvidenceChecklist reports all applicable slots and only blocking omissions.
type EvidenceChecklist struct {
	Version string         `json:"version"`
	Items   []EvidenceItem `json:"items"`
	Missing issueList      `json:"missing"`
}

// EvidenceItem keeps alternatives together as one requirement.
type EvidenceItem struct {
	countrypack.EvidenceRule
	Satisfied bool `json:"satisfied"`
}

type evidenceContext struct {
	kind, form, channel, ground  string
	registration, removed, added bool
	fields                       []fieldDifference
	choices                      []countrypack.TaxChoice
	openTypes                    []string
}

func applicationEvidenceContext(app Application) (evidenceContext, error) {
	c := evidenceContext{kind: app.Kind, form: pointerValue(app.Profile.LegalForm), channel: app.Source, choices: app.Selections}
	if app.Purpose != PurposeProfileAmendment {
		c.registration = true
		return c, nil
	}
	if app.priorProfile == nil {
		return c, ErrStateConflict
	}
	base := *app.priorProfile
	if party.BankChanged(base, app.Profile) {
		c.removed = base.BankReference != nil
		c.added = app.Profile.BankReference != nil
	}
	fields, err := diffProfileValues(base, app.Profile)
	c.fields = fields
	return c, err
}

func (c evidenceContext) matches(r countrypack.EvidenceRule) bool {
	if r.Channel != c.channel || r.PartyKind != "" && r.PartyKind != c.kind || r.LegalForm != "" && r.LegalForm != c.form {
		return false
	}
	if r.TaxType != "" && !c.matchesTaxType(r) {
		return false
	}
	return c.matchesAction(r)
}

func (c evidenceContext) matchesTaxType(r countrypack.EvidenceRule) bool {
	if r.Action != "type_application" && !c.registration {
		return slices.Contains(c.openTypes, r.TaxType)
	}
	return slices.ContainsFunc(c.choices, func(t countrypack.TaxChoice) bool { return t.Type == r.TaxType })
}

func (c evidenceContext) matchesAction(r countrypack.EvidenceRule) bool {
	switch r.Action {
	case "registration":
		return c.registration
	case "profile_change":
		return slices.ContainsFunc(c.fields, func(f fieldDifference) bool {
			return f.FieldPath == r.FieldPath || strings.HasPrefix(f.FieldPath, r.FieldPath+"/")
		})
	case "bank_change":
		return r.Account == "removed_account" && c.removed || r.Account == "new_account" && c.added
	case "type_application":
		return len(c.choices) > 0
	case "closure":
		return c.ground == r.Ground
	}
	return false
}

func (s *Service) evidenceRequirements(c evidenceContext) (countrypack.EvidenceCatalogue, error) {
	cat, err := s.pack.CurrentEvidenceCatalogue()
	if err != nil {
		return cat, validationError(issueList{{Pointer: "/evidence", Reason: "catalogue_unavailable", Detail: "Evidence requirements are unavailable."}})
	}
	rules := []countrypack.EvidenceRule{}
	for _, r := range cat.Entries {
		if c.matches(r) {
			rules = append(rules, r)
		}
	}
	cat.Entries = rules
	return cat, nil
}

func checklist(cat countrypack.EvidenceCatalogue, present func(string) bool) *EvidenceChecklist {
	result := &EvidenceChecklist{Version: cat.Version, Items: []EvidenceItem{}, Missing: issueList{}}
	for _, r := range cat.Entries {
		ok := slices.ContainsFunc(r.Kinds, present)
		result.Items = append(result.Items, EvidenceItem{EvidenceRule: r, Satisfied: ok})
		if !ok && *r.Mandatory {
			result.Missing.add("/evidence", "missing_evidence", "Provide "+strings.Join(r.Kinds, " or ")+".")
		}
	}
	return result
}

func (c *EvidenceChecklist) check() error {
	if len(c.Missing) > 0 {
		return validationError(c.Missing)
	}
	return nil
}

func (s *Service) applicationRequirements(ctx context.Context, tx pgx.Tx, app Application) (countrypack.EvidenceCatalogue, error) {
	c, err := applicationEvidenceContext(app)
	if err != nil {
		return countrypack.EvidenceCatalogue{}, err
	}
	if !c.registration {
		c.openTypes, err = loadOpenTaxTypesForParty(ctx, tx, app.Party)
		if err != nil {
			return countrypack.EvidenceCatalogue{}, err
		}
	}
	return s.evidenceRequirements(c)
}

// Drafts use the newest edition. Historical revisions without a snapshot
// predate the catalogue and must never be evaluated against today's rules.
func (s *Service) readEvidenceChecklist(ctx context.Context, tx pgx.Tx, app *Application) error {
	var cat countrypack.EvidenceCatalogue
	var err error
	if app.State == StateDraft {
		cat, err = s.applicationRequirements(ctx, tx, *app)
	} else {
		cat, err = loadRequirements(ctx, tx, app.Reference, app.Revision)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	app.EvidenceChecklist, _, err = s.attachmentChecklist(ctx, tx, *app, cat)
	return err
}

func (s *Service) attachmentChecklist(ctx context.Context, tx pgx.Tx, app Application, cat countrypack.EvidenceCatalogue) (*EvidenceChecklist, map[string]string, error) {
	items, err := party.ReadEvidence(ctx, tx, app.Reference, app.Revision, s.protectedKey, s.pack.Evidence, s.clock.Now())
	if err != nil {
		return nil, nil, err
	}
	verified := make(map[string]string, len(items))
	for _, item := range items {
		if item.Verified {
			verified[item.Reference] = item.SHA256
		}
	}
	list := checklist(cat, func(kind string) bool { return verified[kind] != "" })
	if len(verified) != len(items) {
		list.Missing = append(list.Missing, unverifiedIssue())
	}
	return list, verified, nil
}

// Later requests use the current approved profile for applicability and
// the original application revision for stored attachments, as for backdating.
func (s *Service) partyRequirements(ctx context.Context, tx pgx.Tx, info partyRecord, c evidenceContext) (countrypack.EvidenceCatalogue, error) {
	profile, found, err := loadPartyProfile(ctx, tx, info.Reference, info.Revision)
	if err != nil {
		return countrypack.EvidenceCatalogue{}, err
	}
	if !found {
		return countrypack.EvidenceCatalogue{}, ErrStateConflict
	}
	c.kind, c.form = info.Kind, pointerValue(profile.LegalForm)
	return s.evidenceRequirements(c)
}

func (s *Service) laterTypeRequirements(ctx context.Context, tx pgx.Tx, info partyRecord, channel string, choices []countrypack.TaxChoice) (countrypack.EvidenceCatalogue, error) {
	if channel == channelStaff {
		channel = sourceAssisted
	}
	cat, err := s.partyRequirements(ctx, tx, info, evidenceContext{channel: channel, choices: choices})
	if err != nil || len(cat.Entries) == 0 {
		return cat, err
	}
	app, found, err := loadApplication(ctx, tx, info.Application, false)
	if err != nil {
		return cat, err
	}
	if !found {
		return cat, ErrStateConflict
	}
	list, _, err := s.attachmentChecklist(ctx, tx, app, cat)
	if err != nil {
		return cat, err
	}
	return cat, list.check()
}

func (s *Service) closureRequirements(ctx context.Context, tx pgx.Tx, info partyRecord, plan groundVerificationPlan, in taxpayerStatusProposalInput) (countrypack.EvidenceCatalogue, error) {
	c := evidenceContext{ground: plan.Verification.Ground, channel: sourceAssisted}
	if in.owner {
		c.channel = channelSelfService
	}
	types, err := loadOpenTaxTypesForParty(ctx, tx, info.Reference)
	if err != nil {
		return countrypack.EvidenceCatalogue{}, err
	}
	c.openTypes = types
	cat, err := s.partyRequirements(ctx, tx, info, c)
	if err != nil {
		return cat, err
	}
	kinds := verifiedEvidenceKinds(c.ground, nil, plan.EvidenceInputs, in.today)
	return cat, checklist(cat, func(kind string) bool { return kinds[kind] }).check()
}
