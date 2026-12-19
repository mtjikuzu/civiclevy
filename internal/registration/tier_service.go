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
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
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
	changes, err := diffProfileValues(base, app.Profile)
	if err != nil {
		return tierRoutePlan{}, err
	}
	paths := make([]string, 0, len(changes))
	for _, change := range changes {
		paths = append(paths, change.FieldPath)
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
			Pointer: "/one_time_code", Reason: reasonMissing, Detail: "one-time code is required",
		}}))
	}
	if err := s.oneTimeCode.Verify(ctx, actor.ID, tierOneRecipient(app.Profile), req.OneTimeCode); err != nil {
		return tierRoutePlan{}, refuse(app.Reference, app.Office, validationError(issueList{{
			Pointer: "/one_time_code", Reason: reasonInvalidValue, Detail: "one-time code verification failed",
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
	switch reply.outcome {
	case CheckOutcomePassed:
		return plan, nil
	case CheckOutcomeFailed:
		return tierRoutePlan{}, refuse(app.Reference, app.Office,
			domain.NewError(domain.CodeInvalid, "registry check failed"))
	default:
		plan.registryHold = true
		return plan, nil
	}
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
				Pointer: "/evidence_references", Reason: reasonInvalidValue, Detail: "evidence references must not be blank",
			}}))
		}
		plan.evidenceReferences = evidence
	}
	return plan, nil
}

// isEmergencyContactChange reports whether app proposes only a Tier 1 phone
// or email change. It does not check the pack option or verify the one-time
// code; the normal Tier 1 route still performs OTP verification before any
// commit.
func (s *Service) isEmergencyContactChange(ctx context.Context, db store.DBTX, app Application) (bool, error) {
	if app.Purpose != PurposeProfileAmendment {
		return false, nil
	}
	base, found, err := loadPartyProfile(ctx, db, app.Party, app.PriorPartyRevision)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	changes, err := diffProfileValues(base, app.Profile)
	if err != nil {
		return false, err
	}
	if len(changes) == 0 {
		return false, nil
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
	actor domain.PrincipalID, now time.Time) (TierRouting, error) {
	route, found, err := loadTierRoute(ctx, tx, app.Reference, app.Revision)
	if err != nil {
		return TierRouting{}, err
	}
	if !found {
		return TierRouting{}, refuse(app.Reference, app.Office,
			domain.NewError(domain.CodeConflict, "amendment tier route is missing"))
	}
	base, found, err := loadPartyProfile(ctx, tx, app.Party, app.PriorPartyRevision)
	if err != nil {
		return TierRouting{}, err
	}
	if !found {
		return TierRouting{}, fmt.Errorf("party profile missing for %s revision %d", app.Party, app.PriorPartyRevision)
	}
	changes, err := diffProfileValues(base, app.Profile)
	if err != nil {
		return TierRouting{}, err
	}
	paths := make([]string, 0, len(changes))
	for _, change := range changes {
		paths = append(paths, change.FieldPath)
	}
	effective, _, _ := s.classifyAmendmentChanges(base, app.Profile, paths)
	if effective != route.Tier {
		return TierRouting{}, refuse(app.Reference, app.Office,
			domain.NewError(domain.CodeConflict, "amendment tier route does not match current changes"))
	}
	if err := s.enforceTierRequirements(ctx, tx, app, actor, route, now); err != nil {
		return TierRouting{}, err
	}
	return route, nil
}

func (s *Service) enforceTierRequirements(ctx context.Context, tx pgx.Tx, app Application,
	actor domain.PrincipalID, route TierRouting, now time.Time) error {
	switch route.Tier {
	case 1:
		return enforceTierOneRequirements(app, route)
	case 2:
		return s.enforceTierTwoRequirements(ctx, tx, app, actor, route)
	case 3:
		return s.enforceTierThreeRequirements(ctx, tx, app, actor, route, now)
	default:
		return nil
	}
}

func enforceTierOneRequirements(app Application, route TierRouting) error {
	if !route.OneTimeVerified {
		return refuse(app.Reference, app.Office,
			domain.NewError(domain.CodeConflict, "tier 1 requires a verified one-time code"))
	}
	return nil
}

func (s *Service) enforceTierTwoRequirements(ctx context.Context, tx pgx.Tx, app Application,
	actor domain.PrincipalID, route TierRouting) error {
	if route.RegistryCheckOutcome != CheckOutcomePassed {
		return refuse(app.Reference, app.Office,
			domain.NewError(domain.CodeConflict, "tier 2 requires a passed registry check"))
	}
	return s.requireIndependentApproval(ctx, tx, app, actor)
}

func (s *Service) enforceTierThreeRequirements(ctx context.Context, tx pgx.Tx, app Application,
	actor domain.PrincipalID, route TierRouting, _ time.Time) error {
	if route.StepUpReference == "" {
		return refuse(app.Reference, app.Office,
			domain.NewError(domain.CodeConflict, "tier 3 requires step-up authentication"))
	}
	if len(route.EvidenceReferences) == 0 {
		return refuse(app.Reference, app.Office,
			domain.NewError(domain.CodeConflict, "tier 3 requires supporting evidence"))
	}
	if route.BankDetailsChanged {
		outcome, found, err := latestVerificationOutcome(ctx, tx, app.Reference, app.Revision, bank)
		if err != nil {
			return err
		}
		if !found || outcome != CheckOutcomePassed {
			return refuse(app.Reference, app.Office,
				domain.NewError(domain.CodeConflict, "tier 3 requires passed bank verification"))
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
	return s.completeAmendmentFromState(ctx, tx, app, actor.ID, "verified one-time code", now, requestID, storedState)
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
