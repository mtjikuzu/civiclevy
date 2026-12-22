package registration

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const ownershipPath = "/profile/ownership"
const directorRole = "director"

func (s *Service) applicationPeople(p party.Profile) ([]OwnershipParty, error) {
	if len(p.OwnershipCipher) == 0 {
		return nil, nil
	}
	return s.openOwnershipPayload(p.OwnershipCipher)
}

func (s *Service) ownershipIssues(p party.Profile, today string) (issueList, error) {
	if p.LegalForm == nil {
		return nil, nil
	}
	people, err := s.applicationPeople(p)
	if err != nil {
		return nil, err
	}
	return checkApplicationPeople(people, s.pack.OwnershipByForm[*p.LegalForm], today), nil
}

func checkApplicationPeople(people []OwnershipParty, rule countrypack.OwnershipRule, today string) issueList {
	issues := issueList{}
	seen := map[string]bool{}
	days := map[string]bool{today: true}
	for i := range people {
		p := &people[i]
		base := fmt.Sprintf("%s/%d", ownershipPath, i)
		validateOwnershipName(p, base, seen, &issues)
		validateOwnershipStakeDates(p, base, &issues)
		validateInterest(p, base, rule, &issues)
		if p.EffectiveEnd > today {
			days[p.EffectiveEnd] = true
		}
		if p.EffectiveStart > today {
			days[p.EffectiveStart] = true
		}
	}
	// Counts and totals can change only at a start or exclusive end.
	reported := map[string]bool{}
	for _, day := range slices.Sorted(maps.Keys(days)) {
		for _, issue := range activeInterests(people, rule, day) {
			if !reported[issue.Detail] {
				issues = append(issues, issue)
				reported[issue.Detail] = true
			}
		}
	}
	return issues
}

func validateInterest(p *OwnershipParty, base string, rule countrypack.OwnershipRule, issues *issueList) {
	if !slices.Contains(rule.Roles, p.Role) && !slices.Contains(rule.Officers, p.Role) {
		issues.add(base+"/role", "not_allowed", "role is not permitted for this legal form")
	}
	if p.Identifier == "" && strings.TrimSpace(p.IdentifierAbsenceReason) == "" {
		issues.add(base+"/identifier", "missing", "provide an identifier or a reason for its absence")
	}
	if (p.Role == "shareholder" || p.Role == "partner") && p.OwnershipPercent == "" && p.ProfitPercent == "" {
		issues.add(base+"/ownership_percent", "missing", "share holding requires an equity or profit percentage")
	}
	validateOwnershipPercentPointer(p.OwnershipPercent, base+"/ownership_percent", issues)
	validateOwnershipPercentPointer(p.ProfitPercent, base+"/profit_percent", issues)
	validateOwnershipPercentPointer(p.VotingPercent, base+"/voting_percent", issues)
}

func activeInterests(people []OwnershipParty, rule countrypack.OwnershipRule, day string) issueList {
	var issues issueList
	counts := map[string]int{}
	ids := map[string]bool{}
	equity, profit, voting := 0, 0, 0
	for _, p := range people {
		if !stakeActive(p, day) {
			continue
		}
		if p.Identifier != "" && ids[p.Identifier] {
			issues.add(ownershipPath, "duplicate", "a person identifier is declared more than once")
		}
		ids[p.Identifier] = true
		counts[p.Role]++
		equity += validatedHundredths(p.OwnershipPercent)
		profit += validatedHundredths(p.ProfitPercent)
		voting += validatedHundredths(p.VotingPercent)
	}
	for _, req := range rule.Requirements {
		n := 0
		for _, role := range req.Roles {
			n += counts[role]
		}
		if n < req.Minimum {
			issues.add(ownershipPath, "missing", fmt.Sprintf("at least %d required for %s", req.Minimum, strings.Join(req.Roles, " or ")))
		}
	}
	for _, kind := range rule.Officers {
		if counts[kind] == 0 {
			issues.add(ownershipPath, "missing", "missing statutory officer "+kind)
		}
	}
	validateOwnershipTotals(equity, voting, profit, ownershipPath, &issues)
	return issues
}

// Classify against the latest approved graph. An independent declaration
// may have superseded the graph captured with the last profile revision.
func (s *Service) ownershipChangePath(ctx context.Context, tx pgx.Tx, app Application) (string, error) {
	taxpayer, found, err := loadTaxpayerByParty(ctx, tx, app.Party)
	if err != nil {
		return "", err
	}
	if !found {
		return "", ErrProfileSuperseded
	}
	if _, err := lockTaxpayer(ctx, tx, taxpayer.Reference); err != nil {
		return "", err
	}
	_, payload, _, err := loadLatestOwnershipVersion(ctx, tx, taxpayer.Reference)
	if err != nil {
		return "", err
	}
	before, err := s.applicationPeople(party.Profile{OwnershipCipher: payload})
	if err != nil {
		return "", err
	}
	after, err := s.applicationPeople(app.Profile)
	if err != nil {
		return "", err
	}
	if slices.Equal(slices.DeleteFunc(before, plainDirector), slices.DeleteFunc(after, plainDirector)) {
		return "/profile/directors", nil
	}
	return ownershipPath, nil
}

func plainDirector(p OwnershipParty) bool {
	return p.Role == directorRole && !p.EffectiveControl && p.OwnershipPercent == "" && p.ProfitPercent == "" && p.VotingPercent == ""
}

func (s *Service) publishOwnership(ctx context.Context, tx pgx.Tx, app Application, previous party.Profile, c completionContext) error {
	// A light entry has a protected party revision but no taxpayer until conversion.
	if app.Purpose == purposeLight {
		return nil
	}
	if bytes.Equal(previous.OwnershipCipher, app.Profile.OwnershipCipher) {
		return nil
	}
	people, err := s.applicationPeople(app.Profile)
	if err != nil {
		return err
	}
	kind := ownershipEntityKindEntity
	if app.Profile.LegalForm != nil && *app.Profile.LegalForm == "trust" {
		kind = ownershipEntityKindTrust
	}
	taxpayer := TaxpayerSummary{Reference: app.TaxpayerRef}
	decl := s.newOwnershipDeclaration("", taxpayer, kind)
	payload := app.Profile.OwnershipCipher
	if err := insertOwnershipDeclaration(ctx, tx, ownershipDeclarationInput{decl: decl, partyRef: app.Party, submittedBy: app.Maker, office: app.Office, payloadCipher: payload, submittedAt: c.now}); err != nil {
		return err
	}
	subject := ownershipSubject{partyInfo: partyRecord{Reference: app.Party, Office: app.Office}, taxpayer: taxpayer}
	_, err = s.commitOwnership(ctx, tx, subject, ownershipDeclarationRow{Decl: decl, Payload: payload}, people, ownershipApproval{
		actor: auth.Principal{ID: c.actor}, requestID: c.requestID, now: c.now,
	})
	return err
}
