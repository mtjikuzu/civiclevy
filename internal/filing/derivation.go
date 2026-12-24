package filing

import (
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing/calendar"
)

// Published version 1 Filing instruction kinds.
const (
	InstructionStart    = "start"
	InstructionPause    = "pause"
	InstructionResume   = "resume"
	InstructionTruncate = "truncate"
	InstructionRestore  = "restore"
	InstructionYearEnd  = "year_end"
	InstructionStub     = "stub"
)

// Derivation comparison outcomes and authority values.
const (
	ComparisonAgree      = "agree"
	ComparisonDiffer     = "differ"
	AuthorityInstruction = "instruction"
	AuthorityFact        = "fact"
)

// InstructionKinds is the closed set of instruction kinds in authority order.
var InstructionKinds = []string{
	InstructionStart,
	InstructionPause,
	InstructionResume,
	InstructionTruncate,
	InstructionRestore,
	InstructionYearEnd,
	InstructionStub,
}

func knownInstructionKind(kind string) bool {
	for _, known := range InstructionKinds {
		if kind == known {
			return true
		}
	}
	return false
}

// ComparisonPeriod is one instruction or derived period. Start is inclusive
// and End is exclusive; DueDate is present when the instruction states one.
type ComparisonPeriod struct {
	Start   string `json:"start"`
	End     string `json:"end"`
	DueDate string `json:"due_date,omitempty"`
}

// DerivationComparison is one recorded shadow comparison row.
type DerivationComparison struct {
	ID                    int64              `json:"-"`
	Kind                  string             `json:"kind"`
	Reference             string             `json:"reference"`
	RegistrationReference string             `json:"registration_reference,omitempty"`
	InstructionPeriods    []ComparisonPeriod `json:"instruction_periods"`
	DerivedPeriods        []ComparisonPeriod `json:"derived_periods"`
	Result                string             `json:"result"`
	SourceEvent           string             `json:"-"`
	RecordedAt            time.Time          `json:"recorded_at"`
}

type instructionTarget struct {
	Registration string
	TaxType      string
	Frequency    string
	PeriodStart  string
	PeriodEnd    string
	DueDate      string
}

// Instruction is the normalized form of one registry version 1 instruction.
type Instruction struct {
	Kind                  string
	Reference             string
	RegistrationReference string
	TaxpayerReference     string
	TaxType               string
	EffectiveDate         string
	Frequency             string
	FiscalYearStart       string
	PreviousYearEnd       string
	NewYearEnd            string
	Transitional          *ComparisonPeriod
	Targets               []instructionTarget
	DueIntervalDays       int
	Time                  time.Time
}

type instructionFacts struct {
	view         RegistrationView
	hasView      bool
	activeDay    string
	suspendedDay string
}

const registrationStateActive = "active"

func compareInstruction(instr Instruction, facts instructionFacts, pack *countrypack.Pack, asOf string) ([]ComparisonPeriod, []ComparisonPeriod, string, error) {
	if pack == nil {
		return nil, nil, "", fmt.Errorf("compare instruction: pack is unavailable")
	}
	var (
		instructionPeriods []ComparisonPeriod
		derivedPeriods     []ComparisonPeriod
		err                error
	)
	switch instr.Kind {
	case InstructionStart:
		instructionPeriods, derivedPeriods, err = compareStart(instr, facts, pack, asOf)
	case InstructionPause:
		instructionPeriods, derivedPeriods, err = comparePause(instr, facts, pack, asOf)
	case InstructionResume:
		instructionPeriods, derivedPeriods, err = compareResume(instr, facts, pack, asOf)
	case InstructionTruncate:
		instructionPeriods, derivedPeriods, err = compareTruncate(instr, facts, pack, asOf)
	case InstructionRestore:
		instructionPeriods, derivedPeriods, err = compareRestore(instr, facts, pack, asOf)
	case InstructionYearEnd, InstructionStub:
		instructionPeriods, derivedPeriods = compareYearEnd(instr, facts, pack)
	default:
		return nil, nil, "", fmt.Errorf("compare instruction: unknown kind %q", instr.Kind)
	}
	if err != nil {
		return nil, nil, "", err
	}
	if instructionPeriods == nil {
		instructionPeriods = []ComparisonPeriod{}
	}
	if derivedPeriods == nil {
		derivedPeriods = []ComparisonPeriod{}
	}
	result := ComparisonDiffer
	if periodsAgree(instructionPeriods, derivedPeriods) {
		result = ComparisonAgree
	}
	return instructionPeriods, derivedPeriods, result, nil
}

func compareStart(instr Instruction, facts instructionFacts, pack *countrypack.Pack, asOf string) ([]ComparisonPeriod, []ComparisonPeriod, error) {
	learnedOn := learnedLocalDay(pack, instr.Time, asOf)
	var derived []ComparisonPeriod
	if facts.hasView && (facts.view.ViewState == "" || facts.view.ViewState == ViewReady) {
		periods, err := startComparisonPeriods(facts.view, pack, asOf, learnedOn)
		if err != nil {
			return nil, nil, err
		}
		derived = periods
	}
	instrView := startInstructionView(instr, facts, pack)
	instructionPeriods, err := startComparisonPeriods(instrView, pack, asOf, learnedOn)
	if err != nil {
		return nil, nil, err
	}
	return instructionPeriods, derived, nil
}

func startComparisonPeriods(view RegistrationView, pack *countrypack.Pack, asOf, learnedOn string) ([]ComparisonPeriod, error) {
	periods, err := schedulePeriods(view, pack, asOf, true)
	if err != nil || len(periods) == 0 {
		return periods, err
	}
	returnType, _ := returnTypeFor(pack, view.TaxType, view.Frequency)
	for i := range periods {
		due, err := calendar.ComputeDueDates(calendar.Period{
			Start: periods[i].Start, End: periods[i].End,
		}, returnType, pack.Calendar)
		if err != nil {
			return nil, err
		}
		if due.OpensOn > learnedOn {
			continue
		}
		effective, err := backPeriodDueDate(due, returnType.BackPeriodGraceDays, learnedOn)
		if err != nil {
			return nil, err
		}
		periods[i].DueDate = effective
	}
	return periods, nil
}

func learnedLocalDay(pack *countrypack.Pack, at time.Time, fallback string) string {
	learned := fallback
	if at.IsZero() || pack == nil {
		return learned
	}
	day, err := pack.LocalDay(at)
	if err != nil || !validDay(day) {
		return learned
	}
	if learned == "" || day < learned {
		return day
	}
	return learned
}

func startInstructionView(instr Instruction, facts instructionFacts, pack *countrypack.Pack) RegistrationView {
	view := facts.view
	if !facts.hasView {
		view = RegistrationView{
			RegistrationReference: instr.RegistrationReference,
			TaxpayerReference:     instr.TaxpayerReference,
			TaxType:               instr.TaxType,
			EffectiveStart:        instr.EffectiveDate,
			Frequency:             instr.Frequency,
			FiscalYearEnd:         pack.Taxes.FiscalYearEnd,
			State:                 registrationStateActive,
			ParentState:           registrationStateActive,
			ViewState:             ViewReady,
		}
		return view
	}
	if instr.EffectiveDate != "" {
		view.EffectiveStart = instr.EffectiveDate
	}
	if instr.Frequency != "" {
		view.Frequency = instr.Frequency
	}
	if instr.TaxType != "" {
		view.TaxType = instr.TaxType
	}
	if instr.RegistrationReference != "" {
		view.RegistrationReference = instr.RegistrationReference
	}
	view.State = registrationStateActive
	view.ParentState = registrationStateActive
	view.ViewState = ViewReady
	return view
}

func comparePause(instr Instruction, facts instructionFacts, pack *countrypack.Pack, asOf string) ([]ComparisonPeriod, []ComparisonPeriod, error) {
	day := instructionDay(instr, pack, asOf)
	derivedDay := facts.suspendedDay
	if derivedDay == "" {
		derivedDay = day
	}
	periods, err := schedulePeriods(facts.view, pack, asOf, false)
	if err != nil || !facts.hasView {
		return filterStarting(periods, day), nil, err
	}
	return filterStarting(periods, day), filterStarting(periods, derivedDay), nil
}

func compareResume(instr Instruction, facts instructionFacts, pack *countrypack.Pack, asOf string) ([]ComparisonPeriod, []ComparisonPeriod, error) {
	day := instr.EffectiveDate
	if day == "" {
		day = instructionDay(instr, pack, asOf)
	}
	periods, err := schedulePeriods(facts.view, pack, asOf, false)
	if err != nil || !facts.hasView {
		return filterStarting(periods, day), nil, err
	}
	derivedDay := facts.activeDay
	if derivedDay == "" {
		derivedDay = facts.view.EffectiveStart
	}
	if derivedDay == "" {
		derivedDay = day
	}
	return filterEndingAfter(periods, day), filterEndingAfter(periods, derivedDay), nil
}

func compareTruncate(instr Instruction, facts instructionFacts, pack *countrypack.Pack, asOf string) ([]ComparisonPeriod, []ComparisonPeriod, error) {
	targets := filteredTargets(instr.Targets, facts.view.RegistrationReference)
	usage := instructionTruncatePeriods(instr, targets, pack)
	derived, err := derivedTruncatePeriods(instr, facts, pack, asOf)
	if err != nil {
		return nil, nil, err
	}
	return usage, derived, nil
}

func instructionTruncatePeriods(instr Instruction, targets []instructionTarget, pack *countrypack.Pack) []ComparisonPeriod {
	if len(targets) == 0 {
		if instr.EffectiveDate == "" {
			return []ComparisonPeriod{}
		}
		end, err := dayAfter(instr.EffectiveDate)
		if err != nil {
			return []ComparisonPeriod{}
		}
		return []ComparisonPeriod{{
			Start:   instr.EffectiveDate,
			End:     end,
			DueDate: truncateDueDate(instr, pack),
		}}
	}
	out := make([]ComparisonPeriod, 0, len(targets))
	for _, target := range targets {
		end, err := dayAfter(target.PeriodEnd)
		if err != nil || target.PeriodStart == "" || target.PeriodEnd == "" {
			continue
		}
		out = append(out, ComparisonPeriod{
			Start:   target.PeriodStart,
			End:     end,
			DueDate: target.DueDate,
		})
	}
	return out
}

func derivedTruncatePeriods(instr Instruction, facts instructionFacts, pack *countrypack.Pack, asOf string) ([]ComparisonPeriod, error) {
	if !facts.hasView {
		return nil, nil
	}
	periods, err := schedulePeriods(facts.view, pack, asOf, false)
	if err != nil {
		return nil, err
	}
	anchor := instr.EffectiveDate
	period, found := periodContaining(periods, anchor)
	if !found {
		return nil, nil
	}
	end, err := dayAfter(anchor)
	if err != nil {
		return nil, err
	}
	period.End = end
	period.DueDate = truncateDueDate(instr, pack)
	return []ComparisonPeriod{period}, nil
}

func truncateDueDate(instr Instruction, pack *countrypack.Pack) string {
	if instr.DueIntervalDays <= 0 || instr.Time.IsZero() || pack == nil {
		return ""
	}
	base, err := pack.LocalDay(instr.Time)
	if err != nil {
		return ""
	}
	due, err := addCalendarDays(base, instr.DueIntervalDays)
	if err != nil {
		return ""
	}
	return due
}

func compareRestore(instr Instruction, facts instructionFacts, pack *countrypack.Pack, asOf string) ([]ComparisonPeriod, []ComparisonPeriod, error) {
	targets := filteredTargets(instr.Targets, facts.view.RegistrationReference)
	instructionPeriods := restoreInstructionPeriods(targets)
	if !facts.hasView {
		return instructionPeriods, nil, nil
	}
	periods, err := schedulePeriods(facts.view, pack, asOf, false)
	if err != nil {
		return nil, nil, err
	}
	if len(targets) == 0 {
		return instructionPeriods, periods, nil
	}
	starts := make(map[string]bool, len(targets))
	for _, target := range targets {
		starts[target.PeriodStart] = true
	}
	derived := make([]ComparisonPeriod, 0, len(targets))
	for _, period := range periods {
		if starts[period.Start] {
			derived = append(derived, period)
		}
	}
	return instructionPeriods, derived, nil
}

func restoreInstructionPeriods(targets []instructionTarget) []ComparisonPeriod {
	if len(targets) == 0 {
		return []ComparisonPeriod{}
	}
	out := make([]ComparisonPeriod, 0, len(targets))
	for _, target := range targets {
		end, err := dayAfter(target.PeriodEnd)
		if err != nil || target.PeriodStart == "" || target.PeriodEnd == "" {
			continue
		}
		out = append(out, ComparisonPeriod{Start: target.PeriodStart, End: end})
	}
	return out
}

func compareYearEnd(instr Instruction, facts instructionFacts, pack *countrypack.Pack) ([]ComparisonPeriod, []ComparisonPeriod) {
	derived := derivedTransitionalPeriod(instr, facts, pack)
	instructionPeriods := instructionTransitionalPeriods(instr, facts, pack)
	return instructionPeriods, derived
}

func derivedTransitionalPeriod(instr Instruction, facts instructionFacts, pack *countrypack.Pack) []ComparisonPeriod {
	if !facts.hasView || (facts.view.ViewState != "" && facts.view.ViewState != ViewReady) {
		return nil
	}
	oldYearEnd := facts.view.FiscalYearEnd
	if oldYearEnd == "" {
		oldYearEnd = pack.Taxes.FiscalYearEnd
	}
	newYearEnd := instr.NewYearEnd
	if newYearEnd == "" {
		newYearEnd = oldYearEnd
	}
	period, ok := transitionalPeriodFor(facts.view.Frequency, facts.view.EffectiveStart, oldYearEnd, newYearEnd, instr, pack)
	if !ok {
		return nil
	}
	return []ComparisonPeriod{period}
}

func instructionTransitionalPeriods(instr Instruction, facts instructionFacts, pack *countrypack.Pack) []ComparisonPeriod {
	if instr.Transitional != nil {
		end, err := dayAfter(instr.Transitional.End)
		if err != nil || instr.Transitional.Start == "" || instr.Transitional.End == "" {
			return []ComparisonPeriod{}
		}
		return []ComparisonPeriod{{Start: instr.Transitional.Start, End: end}}
	}
	oldYearEnd := instr.PreviousYearEnd
	if oldYearEnd == "" {
		oldYearEnd = facts.view.FiscalYearEnd
	}
	newYearEnd := instr.NewYearEnd
	if newYearEnd == "" {
		newYearEnd = oldYearEnd
	}
	period, ok := transitionalPeriodFor(facts.view.Frequency, facts.view.EffectiveStart, oldYearEnd, newYearEnd, instr, pack)
	if !ok {
		return []ComparisonPeriod{}
	}
	return []ComparisonPeriod{period}
}

func transitionalPeriodFor(frequency, effectiveStart, oldYearEnd, newYearEnd string, instr Instruction, pack *countrypack.Pack) (ComparisonPeriod, bool) {
	if frequency == "" || effectiveStart == "" || oldYearEnd == "" || newYearEnd == "" {
		return ComparisonPeriod{}, false
	}
	anchor := anchorDay(instr, pack, effectiveStart)
	oldPeriod, ok := oldPeriodContaining(frequency, effectiveStart, oldYearEnd, anchor)
	if !ok {
		return ComparisonPeriod{}, false
	}
	transitionalStart := oldPeriod.End
	newStart, ok := newPeriodEnd(frequency, newYearEnd, transitionalStart)
	if !ok {
		return ComparisonPeriod{}, false
	}
	return ComparisonPeriod{Start: transitionalStart, End: newStart}, true
}

func anchorDay(instr Instruction, pack *countrypack.Pack, fallback string) string {
	if !instr.Time.IsZero() && pack != nil {
		if day, err := pack.LocalDay(instr.Time); err == nil && validDay(day) {
			return day
		}
	}
	if validDay(instr.EffectiveDate) {
		return instr.EffectiveDate
	}
	return fallback
}

func oldPeriodContaining(frequency, effectiveStart, yearEnd, anchor string) (calendar.Period, bool) {
	through := anchor
	if !validDay(through) || through < effectiveStart {
		through = effectiveStart
	}
	periods, err := calendar.Periods(calendar.Schedule{
		Frequency: frequency, YearEnd: yearEnd, EffectiveStart: effectiveStart, Through: through,
	})
	if err != nil || len(periods) == 0 {
		return calendar.Period{}, false
	}
	for i := len(periods) - 1; i >= 0; i-- {
		if periods[i].Start <= anchor && anchor < periods[i].End {
			return periods[i], true
		}
	}
	return periods[len(periods)-1], true
}

func newPeriodEnd(frequency, yearEnd, start string) (string, bool) {
	periods, err := calendar.Periods(calendar.Schedule{
		Frequency: frequency, YearEnd: yearEnd, EffectiveStart: start, Through: start,
	})
	if err != nil || len(periods) == 0 {
		return "", false
	}
	return periods[0].End, true
}

func schedulePeriods(view RegistrationView, pack *countrypack.Pack, asOf string, requireActive bool) ([]ComparisonPeriod, error) {
	if view.RegistrationReference == "" || view.Frequency == "" || view.EffectiveStart == "" ||
		view.Dormant || view.Exempt {
		return nil, nil
	}
	if requireActive && !registrationActive(view) {
		return nil, nil
	}
	if _, found := returnTypeFor(pack, view.TaxType, view.Frequency); !found {
		return nil, nil
	}
	yearEnd := view.FiscalYearEnd
	if yearEnd == "" {
		yearEnd = pack.Taxes.FiscalYearEnd
	}
	through, err := horizonThrough(asOf, pack.Filing.ObligationHorizonMonths)
	if err != nil {
		return nil, err
	}
	periods, err := calendar.Periods(calendar.Schedule{
		Frequency: view.Frequency, YearEnd: yearEnd,
		EffectiveStart: view.EffectiveStart, Through: through,
	})
	if err != nil {
		return nil, err
	}
	out := make([]ComparisonPeriod, 0, len(periods))
	for _, period := range periods {
		out = append(out, ComparisonPeriod{Start: period.Start, End: period.End})
	}
	return out, nil
}

func filterStarting(periods []ComparisonPeriod, day string) []ComparisonPeriod {
	if day == "" {
		return periods
	}
	out := make([]ComparisonPeriod, 0, len(periods))
	for _, period := range periods {
		if period.Start >= day {
			out = append(out, period)
		}
	}
	return out
}

func filterEndingAfter(periods []ComparisonPeriod, day string) []ComparisonPeriod {
	if day == "" {
		return periods
	}
	out := make([]ComparisonPeriod, 0, len(periods))
	for _, period := range periods {
		if period.End > day {
			out = append(out, period)
		}
	}
	return out
}

func periodContaining(periods []ComparisonPeriod, day string) (ComparisonPeriod, bool) {
	if day == "" {
		return ComparisonPeriod{}, false
	}
	for _, period := range periods {
		if period.Start <= day && day < period.End {
			return period, true
		}
	}
	return ComparisonPeriod{}, false
}

func filteredTargets(targets []instructionTarget, registration string) []instructionTarget {
	if registration == "" {
		return targets
	}
	matching := make([]instructionTarget, 0, len(targets))
	for _, target := range targets {
		if target.Registration == "" || target.Registration == registration {
			matching = append(matching, target)
		}
	}
	if len(matching) == 0 {
		return targets
	}
	return matching
}

func instructionDay(instr Instruction, pack *countrypack.Pack, fallback string) string {
	if validDay(instr.EffectiveDate) {
		return instr.EffectiveDate
	}
	if !instr.Time.IsZero() && pack != nil {
		if day, err := pack.LocalDay(instr.Time); err == nil && validDay(day) {
			return day
		}
	}
	return fallback
}

func periodsAgree(a, b []ComparisonPeriod) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Start != b[i].Start || a[i].End != b[i].End {
			return false
		}
		if (a[i].DueDate != "" || b[i].DueDate != "") && a[i].DueDate != b[i].DueDate {
			return false
		}
	}
	return true
}

func dayAfter(day string) (string, error) {
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return "", fmt.Errorf("invalid day %q: %w", day, err)
	}
	return parsed.AddDate(0, 0, 1).Format(time.DateOnly), nil
}

func addCalendarDays(day string, days int) (string, error) {
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return "", fmt.Errorf("invalid day %q: %w", day, err)
	}
	return parsed.AddDate(0, 0, days).Format(time.DateOnly), nil
}
