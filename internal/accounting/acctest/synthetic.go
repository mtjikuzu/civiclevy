package acctest

import (
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// SyntheticFixedSeed is the fixed seed of the ADR 0004 synthetic journal proof.
const SyntheticFixedSeed int64 = 20261227

const (
	syntheticMonthlyReturn   = "vat_monthly"
	syntheticQuarterlyReturn = "vat_quarterly"
	syntheticFirstPosting    = "first_posting"
	syntheticReservationUse  = "refund"
	syntheticPeriodStart     = "2025-12-01"
	syntheticPeriodEnd       = "2026-01-01"
	syntheticNilStart        = "2025-11-01"
	syntheticNilEnd          = "2025-12-01"
	syntheticTagAPost        = "A-post"

	fieldSchemaID      = "schema_id"
	fieldSchemaVersion = "schema_version"
	fieldRegistration  = "registration_reference"
	fieldTaxType       = "tax_type"
	fieldBusinessRef   = "business_reference"
	fieldCurrency      = "currency"
	fieldKind          = "kind"
	fieldVersionNo     = "version_no"
)

// Operation names one generated synthetic journal operation.
type Operation string

// Synthetic operations cover the ADR 0004 cases and identity rules.
const (
	OpPost              Operation = "post"
	OpReversal          Operation = "reversal"
	OpReplacement       Operation = "replacement"
	OpNil               Operation = "nil"
	OpReplay            Operation = "replay"
	OpRetryChanged      Operation = "retry_changed"
	OpDuplicateDelivery Operation = "duplicate_delivery"
	OpReserve           Operation = "reserve"
	OpReserveRace       Operation = "reserve_race"
)

// Outcome is the result a generated step expects.
type Outcome string

// Synthetic step outcomes.
const (
	OutcomeApplied          Outcome = "applied"
	OutcomeReplay           Outcome = "replay"
	OutcomeHandoffConflict  Outcome = "handoff_reference_conflict"
	OutcomeBusinessConflict Outcome = "business_reference_conflict"
	OutcomeReserved         Outcome = "reserved"
	OutcomeOneReservation   Outcome = "one_reservation"
)

// SyntheticAccount identifies one taxpayer account in a generated sequence.
type SyntheticAccount struct {
	Registration string
	Taxpayer     string
	TaxType      string
	Currency     string
}

// Reservation is one generated credit reservation input.
type Reservation struct {
	Purpose   string
	Reference string
	Minor     int64
}

// SyntheticStep is one operation in a generated sequence.
type SyntheticStep struct {
	Operation       Operation
	Account         int
	At              time.Time
	Handoff         Payload
	ReplayOf        string
	CreditReference string
	Reservation     Reservation
	Race            [2]Reservation
	RaceOrder       int
	Outcome         Outcome
}

// SyntheticSequence is one seeded synthetic journal workload.
type SyntheticSequence struct {
	Seed     int64
	Accounts []SyntheticAccount
	Steps    []SyntheticStep
}

// Synthetic generates one deterministic sequence from seed against the fixtures.
func Synthetic(f Fixtures, seed int64) SyntheticSequence {
	r := &syntheticRand{state: uint64(seed)} //nolint:gosec // seeds are non-negative test identifiers
	base := f.Clock.Now().UTC()
	due := countrypack.StatutoryDay(f.Pack, base.AddDate(0, 0, -32))
	nilDue := countrypack.StatutoryDay(f.Pack, base.AddDate(0, 0, -70))
	filedOn := countrypack.StatutoryDay(f.Pack, base)
	at := base
	next := func() time.Time { at = at.Add(time.Minute); return at }
	var steps []SyntheticStep
	add := func(step SyntheticStep) {
		step.At = next()
		steps = append(steps, step)
	}
	newAccount := func(slot int) SyntheticAccount {
		tag := fmt.Sprintf("%d-%d", seed, slot)
		return SyntheticAccount{
			Registration: "CLREG-SYN-" + tag, Taxpayer: "TP-SYN-" + tag,
			TaxType: "vat", Currency: f.Pack.Currency,
		}
	}
	ref := func(tag string) string { return fmt.Sprintf("HO-SYN-%d-%s", seed, tag) }
	seq := SyntheticSequence{Seed: seed}
	builder := syntheticHandoffBuilder{seq: &seq, filedOn: filedOn, filedAt: base, due: due, nilDue: nilDue}
	switch seed & 3 {
	case 0:
		seq.Accounts = []SyntheticAccount{newAccount(0)}
		principal := r.between(100_00, 900_00)
		replacement := principal + 1 + r.between(0, 10_000)
		retA := fmt.Sprintf("RET-SYN-%d-A", seed)
		postA1 := postReference(retA, 1)
		postA := builder.handoff(0, retA, syntheticMonthlyReturn, ref(syntheticTagAPost), syntheticFirstPosting,
			[]Payload{syntheticPost(f, retA, 1, principal)})
		add(SyntheticStep{Operation: OpDuplicateDelivery, Account: 0, Handoff: postA, Outcome: OutcomeApplied})
		outcome, retryRef := OutcomeHandoffConflict, ref(syntheticTagAPost)
		if (seed/4)&1 != 0 {
			outcome, retryRef = OutcomeBusinessConflict, ref("A-business")
		}
		add(SyntheticStep{Operation: OpRetryChanged, Account: 0, Outcome: outcome, Handoff: builder.handoff(0, retA, syntheticMonthlyReturn,
			retryRef, syntheticFirstPosting, []Payload{syntheticPost(f, retA, 1, principal+100)})})
		replace := builder.handoff(0, retA, syntheticMonthlyReturn, ref("A-replace"), "supersede",
			[]Payload{syntheticReverse(f, retA, 1, postA1, principal), syntheticPost(f, retA, 2, replacement)})
		add(SyntheticStep{Operation: OpReplacement, Account: 0, Handoff: replace, Outcome: OutcomeApplied})
		add(SyntheticStep{Operation: OpReplay, Account: 0, Handoff: replace, ReplayOf: ref("A-replace"), Outcome: OutcomeReplay})
	case 1:
		seq.Accounts = []SyntheticAccount{newAccount(0), newAccount(1)}
		other := r.between(100_00, 900_00)
		retB := fmt.Sprintf("RET-SYN-%d-B", seed)
		retN := fmt.Sprintf("RET-SYN-%d-N", seed)
		add(SyntheticStep{Operation: OpNil, Account: 1, Outcome: OutcomeApplied,
			Handoff: builder.handoff(1, retN, syntheticQuarterlyReturn, ref("N-nil"), syntheticFirstPosting,
				[]Payload{syntheticPost(f, retN, 1, 0)})})
		add(SyntheticStep{Operation: OpPost, Account: 0, Outcome: OutcomeApplied,
			Handoff: builder.handoff(0, retB, syntheticMonthlyReturn, ref("B-post"), syntheticFirstPosting,
				[]Payload{syntheticPost(f, retB, 1, other)})})
		postB := postReference(retB, 1)
		add(SyntheticStep{Operation: OpReversal, Account: 0, Outcome: OutcomeApplied,
			Handoff: builder.handoff(0, retB, syntheticMonthlyReturn, ref("B-cancel"), "cancel",
				[]Payload{syntheticReverse(f, retB, 1, postB, other)})})
	case 2:
		seq.Accounts = []SyntheticAccount{newAccount(0)}
		credit := r.between(100_00, 900_00)
		retC := fmt.Sprintf("RET-SYN-%d-C", seed)
		add(SyntheticStep{Operation: OpPost, Account: 0, Outcome: OutcomeApplied,
			Handoff: builder.handoff(0, retC, syntheticMonthlyReturn, ref("C-credit"), syntheticFirstPosting,
				[]Payload{syntheticPost(f, retC, 1, -credit)})})
		postC := postReference(retC, 1)
		single := Reservation{Purpose: syntheticReservationUse, Reference: fmt.Sprintf("RS-SYN-%d-1", seed), Minor: credit / 4}
		add(SyntheticStep{Operation: OpReserve, Account: 0, CreditReference: postC, Reservation: single, Outcome: OutcomeReserved})
		raceAmount := credit/2 + 1
		race := [2]Reservation{
			{Purpose: syntheticReservationUse, Reference: fmt.Sprintf("RS-SYN-%d-A", seed), Minor: raceAmount},
			{Purpose: syntheticReservationUse, Reference: fmt.Sprintf("RS-SYN-%d-B", seed), Minor: raceAmount},
		}
		add(SyntheticStep{Operation: OpReserveRace, Account: 0, CreditReference: postC, Race: race,
			RaceOrder: int(r.between(0, 2)), Outcome: OutcomeOneReservation})
	case 3:
		seq.Accounts = []SyntheticAccount{newAccount(0), newAccount(1)}
		principal := r.between(100_00, 900_00)
		credit := r.between(100_00, 900_00)
		retA := fmt.Sprintf("RET-SYN-%d-A", seed)
		retC := fmt.Sprintf("RET-SYN-%d-C", seed)
		add(SyntheticStep{Operation: OpPost, Account: 0, Outcome: OutcomeApplied,
			Handoff: builder.handoff(0, retA, syntheticMonthlyReturn, ref(syntheticTagAPost), syntheticFirstPosting,
				[]Payload{syntheticPost(f, retA, 1, principal)})})
		add(SyntheticStep{Operation: OpPost, Account: 1, Outcome: OutcomeApplied,
			Handoff: builder.handoff(1, retC, syntheticMonthlyReturn, ref("C-credit"), syntheticFirstPosting,
				[]Payload{syntheticPost(f, retC, 1, -credit)})})
		postC := postReference(retC, 1)
		single := Reservation{Purpose: syntheticReservationUse, Reference: fmt.Sprintf("RS-SYN-%d-1", seed), Minor: credit / 4}
		add(SyntheticStep{Operation: OpReserve, Account: 1, CreditReference: postC, Reservation: single, Outcome: OutcomeReserved})
		raceAmount := credit/2 + 1
		race := [2]Reservation{
			{Purpose: syntheticReservationUse, Reference: fmt.Sprintf("RS-SYN-%d-A", seed), Minor: raceAmount},
			{Purpose: syntheticReservationUse, Reference: fmt.Sprintf("RS-SYN-%d-B", seed), Minor: raceAmount},
		}
		add(SyntheticStep{Operation: OpReserveRace, Account: 1, CreditReference: postC, Race: race,
			RaceOrder: int(r.between(0, 2)), Outcome: OutcomeOneReservation})
	}
	seq.Steps = steps
	return seq
}

// SyntheticBatch generates count deterministic sequences from one fixed seed.
func SyntheticBatch(f Fixtures, seed int64, count int) []SyntheticSequence {
	sequences := make([]SyntheticSequence, count)
	for i := range sequences {
		sequences[i] = Synthetic(f, seed+int64(i))
	}
	return sequences
}

type syntheticHandoffInput struct {
	account                                       SyntheticAccount
	returnRef, returnType, periodStart, periodEnd string
	due, handoffRef, cause, filedOn               string
	filedAt                                       time.Time
	nilEntry                                      bool
	entries                                       []Payload
}

type syntheticHandoffBuilder struct {
	seq         *SyntheticSequence
	filedOn     string
	filedAt     time.Time
	due, nilDue string
}

func (b syntheticHandoffBuilder) handoff(account int, ret, returnType, handoffRef, cause string, entries []Payload) Payload {
	start, end, dueOn := syntheticPeriodStart, syntheticPeriodEnd, b.due
	if returnType == syntheticQuarterlyReturn {
		start, end, dueOn = syntheticNilStart, syntheticNilEnd, b.nilDue
	}
	return syntheticHandoff(syntheticHandoffInput{
		account: b.seq.Accounts[account], returnRef: ret, returnType: returnType,
		periodStart: start, periodEnd: end, due: dueOn, handoffRef: handoffRef, cause: cause,
		filedOn: b.filedOn, filedAt: b.filedAt, nilEntry: returnType == syntheticQuarterlyReturn, entries: entries,
	})
}

func syntheticHandoff(in syntheticHandoffInput) Payload {
	return Payload{
		fieldSchemaID: "LiabilityHandoffRequested", fieldSchemaVersion: 1,
		"handoff_reference": in.handoffRef, fieldRegistration: in.account.Registration,
		"taxpayer_reference": in.account.Taxpayer, fieldTaxType: in.account.TaxType,
		"return_reference": in.returnRef, "return_type": in.returnType,
		"period_start": in.periodStart, "period_end": in.periodEnd, "cause": in.cause,
		"due_date": in.due, "statutory_due_date": in.due,
		"filed_at": in.filedAt, "filed_on": in.filedOn, "first_filed_on": in.filedOn,
		"lateness":           Payload{"days_late": 0, "late_filings_in_lookback": 0, "nil": in.nilEntry, "deemed": false},
		"refund_verify_hold": false,
		"entries":            in.entries,
	}
}

func postReference(ret string, version int) string {
	return fmt.Sprintf("%s/v%d/post/1", ret, version)
}

func syntheticPost(f Fixtures, ret string, version int, minor int64) Payload {
	return Payload{
		fieldKind: "post", fieldBusinessRef: postReference(ret, version),
		fieldVersionNo: version, amountField: f.amount(minor), fieldCurrency: f.Pack.Currency,
	}
}

func syntheticReverse(f Fixtures, ret string, version int, target string, minor int64) Payload {
	return Payload{
		fieldKind: "reverse", fieldBusinessRef: fmt.Sprintf("%s/v%d/reverse/1", ret, version),
		"version_no": version, "reverses": target, amountField: f.amount(minor), fieldCurrency: f.Pack.Currency,
	}
}

// SplitMix64 keeps synthetic values deterministic without global random state.
type syntheticRand struct{ state uint64 }

func (r *syntheticRand) next() uint64 {
	r.state += 0x9e3779b97f4a7c15
	z := r.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (r *syntheticRand) between(minimum, maximum int64) int64 {
	span := maximum - minimum + 1
	return minimum + int64(r.next()%uint64(span)) //nolint:gosec // bounded positive test range
}
