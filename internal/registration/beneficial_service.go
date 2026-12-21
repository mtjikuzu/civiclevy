package registration

import (
	"context"
	"fmt"
	"math/big"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	beneficialReadReason   = "effective_ownership"
	parentRelationshipKind = "parent"
)

// EffectiveOwnershipAsOf walks the approved ownership graph as of day for the
// queried taxpayer and aggregates distinct paths per natural person for scoped
// staff (checker or auditor in the party's serving office).
func (s *Service) EffectiveOwnershipAsOf(ctx context.Context, actor auth.Principal, requestID, tin, day string) (EffectiveOwnership, error) {
	if day == "" {
		day = s.clock.Now().UTC().Format("2006-01-02")
	}
	if !validDay(day) {
		return EffectiveOwnership{}, validationError(issueList{{Pointer: datePointer, Reason: reasonInvalidDate, Detail: detailInvalidDate}})
	}
	var out EffectiveOwnership
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, err := s.effectiveOwnershipTx(ctx, tx, actor, requestID, tin, day)
		if err != nil {
			return err
		}
		out = result
		return nil
	})
	if err != nil {
		return EffectiveOwnership{}, err
	}
	return out, nil
}

func (s *Service) effectiveOwnershipTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, tin, day string) (EffectiveOwnership, error) {
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return EffectiveOwnership{}, err
	}
	if !found || !actor.HasAnyRole(auth.RoleChecker, auth.RoleAuditor) || !s.officeMatches(actor, partyInfo.Office) {
		if err := s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: purposeOwnershipRead, targetKind: refusalTargetOwnership, reason: refusalReasonNotFound}); err != nil {
			return EffectiveOwnership{}, err
		}
		return EffectiveOwnership{}, domain.ErrNotFound
	}
	walker := newOwnershipWalker(s, tx, day)
	if err := walker.walkRoot(ctx, tin); err != nil {
		return EffectiveOwnership{}, err
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: partyInfo.Office, requestID: requestID, purpose: purposeOwnershipRead, targetKind: refusalTargetOwnership, target: partyInfo.Reference, reason: beneficialReadReason}); err != nil {
		return EffectiveOwnership{}, err
	}
	return EffectiveOwnership{
		Taxpayer: taxpayer.Reference, TIN: tin, AsOf: day,
		Owners: walker.owners.sorted(), Cycles: walker.cycles,
	}, nil
}

type graphNode struct {
	tin     string
	owners  []OwnershipParty
	parents []party.Relationship
}

type ownershipWalker struct {
	svc     *Service
	tx      pgx.Tx
	day     string
	cache   map[string]*graphNode
	owners  *ownerAggregation
	cycles  []CycleFlag
	visited map[string]bool
}

func newOwnershipWalker(svc *Service, tx pgx.Tx, day string) *ownershipWalker {
	return &ownershipWalker{
		svc: svc, tx: tx, day: day,
		cache: map[string]*graphNode{}, owners: newOwnerAggregation(),
		cycles: []CycleFlag{}, visited: map[string]bool{},
	}
}

func (w *ownershipWalker) loadNode(ctx context.Context, tin string) (*graphNode, error) {
	if node, ok := w.cache[tin]; ok {
		return node, nil
	}
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, w.tx, tin)
	if err != nil {
		return nil, err
	}
	if !found {
		w.cache[tin] = nil
		return nil, nil
	}
	node, err := w.buildNode(ctx, partyInfo, taxpayer)
	if err != nil {
		return nil, err
	}
	w.cache[tin] = node
	return node, nil
}

func (w *ownershipWalker) buildNode(ctx context.Context, partyInfo partyRecord, taxpayer TaxpayerSummary) (*graphNode, error) {
	profile, found, err := loadPartyProfile(ctx, w.tx, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("party profile missing for %s", partyInfo.Reference)
	}
	node := &graphNode{tin: taxpayer.TIN}
	for _, rel := range activeRelationships(profile.Relationships, w.day) {
		if rel.Kind == parentRelationshipKind && rel.OwnershipPercent != "" {
			node.parents = append(node.parents, rel)
		}
	}
	_, payload, ok, err := loadLatestOwnershipVersion(ctx, w.tx, taxpayer.Reference)
	if err != nil {
		return nil, err
	}
	if !ok {
		return node, nil
	}
	parties, err := w.svc.openOwnershipPayload(payload)
	if err != nil {
		return nil, err
	}
	for _, p := range parties {
		if p.OwnershipPercent != "" && stakeActive(p, w.day) {
			node.owners = append(node.owners, p)
		}
	}
	return node, nil
}

func stakeActive(p OwnershipParty, day string) bool {
	if p.EffectiveStart != "" && p.EffectiveStart > day {
		return false
	}
	if p.EffectiveEnd != "" && p.EffectiveEnd <= day {
		return false
	}
	return true
}

func (w *ownershipWalker) walkRoot(ctx context.Context, tin string) error {
	node, err := w.loadNode(ctx, tin)
	if err != nil || node == nil {
		return err
	}
	w.visited[tin] = true
	err = w.walkNode(ctx, node, nil, big.NewRat(100, 1), []string{tin})
	delete(w.visited, tin)
	return err
}

func (w *ownershipWalker) walkNode(ctx context.Context, node *graphNode, prefix []PathLink, percent *big.Rat, path []string) error {
	for _, owner := range node.owners {
		w.recordDirect(node.tin, owner, prefix, percent)
	}
	for _, link := range node.parents {
		if err := w.followParent(ctx, node.tin, link, prefix, percent, path); err != nil {
			return err
		}
	}
	return nil
}

func (w *ownershipWalker) recordDirect(tin string, owner OwnershipParty, prefix []PathLink, percent *big.Rat) {
	ownerPercent, ok := percentRat(owner.OwnershipPercent)
	if !ok {
		return
	}
	key := ownershipOwnerKey(owner)
	links := appendLink(prefix, PathLink{From: tin, To: key, Percent: owner.OwnershipPercent})
	total := new(big.Rat).Mul(percent, ownerPercent)
	total.Quo(total, big.NewRat(100, 1))
	w.owners.add(owner.FullName, owner.Identifier, key, OwnershipPath{Links: links, Percent: formatPercent(total)}, total)
}

func (w *ownershipWalker) followParent(ctx context.Context, from string, link party.Relationship, prefix []PathLink, percent *big.Rat, path []string) error {
	linkPercent, ok := percentRat(link.OwnershipPercent)
	if !ok {
		return nil
	}
	links := appendLink(prefix, PathLink{From: from, To: link.TIN, Percent: link.OwnershipPercent})
	if w.visited[link.TIN] {
		w.cycles = append(w.cycles, CycleFlag{Path: appendStrings(path, link.TIN), RepeatedTIN: link.TIN})
		return nil
	}
	total := new(big.Rat).Mul(percent, linkPercent)
	total.Quo(total, big.NewRat(100, 1))
	parent, err := w.loadNode(ctx, link.TIN)
	if err != nil {
		return err
	}
	if parent == nil {
		w.owners.add(link.TIN, "", link.TIN, OwnershipPath{Links: links, Percent: formatPercent(total)}, total)
		return nil
	}
	w.visited[link.TIN] = true
	err = w.walkNode(ctx, parent, links, total, appendStrings(path, link.TIN))
	delete(w.visited, link.TIN)
	return err
}

func ownershipOwnerKey(p OwnershipParty) string {
	if p.Identifier != "" {
		return p.Identifier
	}
	return p.FullName
}

func appendLink(prefix []PathLink, link PathLink) []PathLink {
	out := make([]PathLink, 0, len(prefix)+1)
	out = append(out, prefix...)
	return append(out, link)
}

func appendStrings(path []string, value string) []string {
	out := make([]string, 0, len(path)+1)
	out = append(out, path...)
	return append(out, value)
}

type ownerAggregation struct {
	byKey map[string]*ownerRecord
}

type ownerRecord struct {
	EO    EffectiveOwner
	total *big.Rat
}

func newOwnerAggregation() *ownerAggregation {
	return &ownerAggregation{byKey: map[string]*ownerRecord{}}
}

func (a *ownerAggregation) add(fullName, identifier, key string, path OwnershipPath, percent *big.Rat) {
	record, ok := a.byKey[key]
	if !ok {
		record = &ownerRecord{
			EO:    EffectiveOwner{Key: key, FullName: fullName, Identifier: identifier},
			total: new(big.Rat),
		}
		a.byKey[key] = record
	}
	if record.EO.FullName == "" {
		record.EO.FullName = fullName
	}
	record.EO.Paths = append(record.EO.Paths, path)
	record.total.Add(record.total, percent)
}

func (a *ownerAggregation) sorted() []EffectiveOwner {
	keys := make([]string, 0, len(a.byKey))
	for key := range a.byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]EffectiveOwner, 0, len(keys))
	for _, key := range keys {
		record := a.byKey[key]
		record.EO.EffectivePercent = formatPercent(record.total)
		out = append(out, record.EO)
	}
	return out
}

func percentRat(raw string) (*big.Rat, bool) {
	parsed, err := domain.ParseDecimal(raw, 2)
	if err != nil || !parsed.IsPositive() {
		return nil, false
	}
	rat, ok := new(big.Rat).SetString(parsed.String())
	if !ok || rat.Cmp(big.NewRat(100, 1)) > 0 {
		return nil, false
	}
	return rat, true
}

func formatPercent(value *big.Rat) string {
	if value.Sign() == 0 {
		return "0"
	}
	den := new(big.Int).Set(value.Denom())
	twos, fives := 0, 0
	for {
		q, rem := new(big.Int).QuoRem(den, big.NewInt(2), new(big.Int))
		if rem.Sign() != 0 {
			break
		}
		den = q
		twos++
	}
	for {
		q, rem := new(big.Int).QuoRem(den, big.NewInt(5), new(big.Int))
		if rem.Sign() != 0 {
			break
		}
		den = q
		fives++
	}
	if den.Cmp(big.NewInt(1)) != 0 {
		return value.RatString()
	}
	k := max(twos, fives)
	scaled := new(big.Int).Set(value.Num())
	scaled.Mul(scaled, powInt(2, k-twos))
	scaled.Mul(scaled, powInt(5, k-fives))
	return decimalString(scaled, k)
}

func powInt(base int64, exp int) *big.Int {
	return new(big.Int).Exp(big.NewInt(base), big.NewInt(int64(exp)), nil)
}

func decimalString(scaled *big.Int, decimals int) string {
	s := scaled.String()
	if decimals == 0 {
		return s
	}
	if len(s) <= decimals {
		s = strings.Repeat("0", decimals-len(s)+1) + s
	}
	whole := s[:len(s)-decimals]
	frac := strings.TrimRight(s[len(s)-decimals:], "0")
	if frac == "" {
		return whole
	}
	return whole + "." + frac
}
