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
	if r.TaxType != "" && !slices.ContainsFunc(c.choices, func(t countrypack.TaxChoice) bool { return t.Type == r.TaxType }) {
		return false
	}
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

func (s *Service) applicationRequirements(app Application) (countrypack.EvidenceCatalogue, error) {
	c, err := applicationEvidenceContext(app)
	if err != nil {
		return countrypack.EvidenceCatalogue{}, err
	}
	return s.evidenceRequirements(c)
}

// Drafts use the newest edition. Historical revisions without a snapshot
// predate the catalogue and must never be evaluated against today's rules.
func (s *Service) readEvidenceChecklist(ctx context.Context, tx pgx.Tx, app *Application) error {
	var cat countrypack.EvidenceCatalogue
	var err error
	if app.State == StateDraft {
		cat, err = s.applicationRequirements(*app)
	} else {
		cat, err = loadRequirements(ctx, tx, app.Reference, app.Revision)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	items, err := party.ReadEvidence(ctx, tx, app.Reference, app.Revision, s.protectedKey, s.pack.Evidence, s.clock.Now())
	if err != nil {
		return err
	}
	app.EvidenceChecklist = checklist(cat, func(kind string) bool {
		return slices.ContainsFunc(items, func(item party.Attachment) bool { return item.Verified && item.Reference == kind })
	})
	return nil
}
