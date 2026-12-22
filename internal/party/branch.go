package party

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	branchReferencePath = "/reference"
	branchesPath        = "/profile/branches"
	closingPath         = "/closing_date"
	reopenPath          = "/reopening_reason"
	openingPath         = "/opening_date"
)

func branchPath(i int) string { return fmt.Sprintf("%s/%d", branchesPath, i) }

func validateEstablishments(branches []Branch, purpose string, pack *countrypack.Pack, out *issueList) {
	seen := make(map[string]bool, len(branches))
	mains := 0
	for i, b := range branches {
		path := branchPath(i)
		if b.Main {
			mains++
		}
		if seen[b.Reference] {
			out.add(path+branchReferencePath, "duplicate", "branch reference already used")
		}
		seen[b.Reference] = true
		validateEstablishment(b, path, pack, out)
		if purpose != PurposeProfileAmendment {
			validateNewBranch(b, path, out)
		}
	}
	if len(branches) > 0 && mains != 1 {
		out.add(branchesPath, "invalid_main", "exactly one open branch must be main")
	}
}

func validateEstablishment(b Branch, path string, pack *countrypack.Pack, out *issueList) {
	if checkText(&b.Reference, path+branchReferencePath, 64, true, out) && strings.TrimSpace(b.Reference) != b.Reference {
		out.add(path+branchReferencePath, "invalid_format", "reference cannot start or end with whitespace")
	}
	checkText(&b.Name, path+"/name", 160, true, out)
	if b.EstablishmentCategory != nil && !slices.Contains(pack.EstablishmentCategories, *b.EstablishmentCategory) {
		out.add(path+"/establishment_category", "unknown_code", "unknown establishment category")
	}
	if !validCalendarDate(b.OpeningDate) {
		out.add(path+openingPath, "invalid_date", reasonCalendarDate)
	}
	validateBranchClosure(b, path, out)
}

func validateBranchClosure(b Branch, path string, out *issueList) {
	if b.ClosingDate == "" {
		if b.ClosingReason != "" {
			out.add(path+closingPath, "missing", "closing date required with closing reason")
		}
		if b.ReopeningReason != "" {
			checkText(&b.ReopeningReason, path+reopenPath, 500, true, out)
		}
		return
	}
	if b.Main {
		out.add(path+"/main", "not_allowed", "mark another branch main before closing this branch")
	}
	if !validCalendarDate(b.ClosingDate) || b.ClosingDate <= b.OpeningDate {
		out.add(path+closingPath, "invalid_date", "closing date must be after opening date")
	}
	checkText(&b.ClosingReason, path+"/closing_reason", 500, true, out)
	if b.ReopeningReason != "" {
		out.add(path+reopenPath, "not_allowed", "closed branch cannot carry a reopening reason")
	}
}

func validateNewBranch(b Branch, path string, out *issueList) {
	if b.ClosingDate != "" || b.ReopeningReason != "" {
		out.add(path, "not_allowed", "new branches must start open without a reopening reason")
	}
}

func branchesByReference(branches []Branch) map[string]Branch {
	byRef := make(map[string]Branch, len(branches))
	for _, b := range branches {
		byRef[b.Reference] = b
	}
	return byRef
}

func validateBranchChanges(base, proposed []Branch, out *issueList) {
	if len(base) > 0 && len(proposed) == 0 {
		out.add(branchesPath, "missing", "designate a replacement before removing the main branch")
	}
	previous := branchesByReference(base)
	for i, b := range proposed {
		old, found := previous[b.Reference]
		path := branchPath(i)
		if !found {
			validateNewBranch(b, path, out)
			continue
		}
		if b.OpeningDate != old.OpeningDate {
			out.add(path+openingPath, "not_allowed", "original opening date must be retained")
		}
		validateBranchTransition(old, b, path, out)
	}
}

// The current snapshot carries the reason for the last transition. Older
// closures and reopenings remain on their respective approved revisions.
func validateBranchTransition(old, b Branch, path string, out *issueList) {
	switch {
	case old.ClosingDate != "" && b.ClosingDate == "":
		if strings.TrimSpace(b.ReopeningReason) == "" {
			out.add(path+reopenPath, "missing", "reopening requires a reason")
		}
	case old.ClosingDate != "":
		if old.ClosingDate != b.ClosingDate || old.ClosingReason != b.ClosingReason {
			out.add(path+closingPath, "not_allowed", "branch is already closed")
		}
	case b.ClosingDate == "" && b.ReopeningReason != old.ReopeningReason:
		out.add(path+reopenPath, "not_allowed", "only a closed branch can reopen")
	}
}
