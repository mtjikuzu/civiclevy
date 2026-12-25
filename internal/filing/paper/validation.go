package paper

import (
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

type receiptValidator struct {
	pack   *countrypack.Pack
	today  time.Time
	issues []api.FieldError
}

func validateReceiptInput(in ReceiptInput, pack *countrypack.Pack,
	today string,
) (ReceiptInput, []api.FieldError) {
	todayDate, err := time.Parse(time.DateOnly, today)
	if err != nil {
		return in, []api.FieldError{{
			Pointer: pointerStampDate, Reason: reasonInvalidFormat,
			Detail: "the current statutory local day is invalid",
		}}
	}
	in.TIN = strings.TrimSpace(in.TIN)
	in.ReturnType = strings.TrimSpace(in.ReturnType)
	in.PeriodStart = strings.TrimSpace(in.PeriodStart)
	in.StampDate = strings.TrimSpace(in.StampDate)
	in.Office = strings.TrimSpace(in.Office)
	v := receiptValidator{pack: pack, today: todayDate}
	v.checkTIN(in.TIN)
	v.checkReturnType(in.ReturnType, in.PeriodStart)
	v.checkPeriodStart(in.PeriodStart)
	v.checkStampDate(in.StampDate)
	v.checkOffice(in.Office)
	return in, v.issues
}

func (v *receiptValidator) add(pointer, reason, detail string) {
	v.issues = append(v.issues, api.FieldError{
		Pointer: pointer, Reason: reason, Detail: detail,
	})
}

func (v *receiptValidator) checkTIN(tin string) {
	if tin == "" {
		v.add(pointerTin, reasonRequired, "a taxpayer TIN is required")
		return
	}
	if v.pack == nil || !v.pack.TINRule().ValidTIN(tin) {
		v.add(pointerTin, reasonInvalidTIN, "taxpayer TIN does not satisfy the pack format")
	}
}

func (v *receiptValidator) checkReturnType(returnType, periodStart string) {
	if returnType == "" {
		v.add(pointerReturnType, reasonRequired, "a return type is required")
		return
	}
	if v.pack == nil {
		return
	}
	if _, ok := v.pack.ReturnType(returnType); !ok {
		v.add(pointerReturnType, reasonUnknownCode, "return type is not configured by the pack")
		return
	}
	if !validDay(periodStart) {
		return
	}
	if _, ok := v.pack.ReturnDefinition(returnType, periodStart); !ok {
		v.add(pointerReturnType, reasonDefinitionAbsent,
			"no return definition is in force for that return type and period")
	}
}

func (v *receiptValidator) checkPeriodStart(periodStart string) {
	if periodStart == "" {
		v.add(pointerPeriodStart, reasonRequired, "a period start is required")
		return
	}
	if !validDay(periodStart) {
		v.add(pointerPeriodStart, reasonInvalidFormat,
			"period_start must be a date in YYYY-MM-DD form")
	}
}

func (v *receiptValidator) checkStampDate(stampDate string) {
	if stampDate == "" {
		v.add(pointerStampDate, reasonRequired, "a stamp date is required")
		return
	}
	stamp, ok := parseDay(stampDate)
	if !ok {
		v.add(pointerStampDate, reasonInvalidFormat,
			"stamp_date must be a date in YYYY-MM-DD form")
		return
	}
	if stamp.After(v.today) {
		v.add(pointerStampDate, reasonStampFuture,
			"stamp date cannot be later than the current statutory local day")
		return
	}
	backdate := 0
	if v.pack != nil {
		backdate = v.pack.Filing.Paper.StampBackdateDays
	}
	oldest := v.today.AddDate(0, 0, -backdate)
	if stamp.Before(oldest) {
		v.add(pointerStampDate, reasonStampTooOld,
			fmt.Sprintf("stamp date may be at most %d days before today", backdate))
	}
}

func (v *receiptValidator) checkOffice(office string) {
	if office == "" {
		v.add(pointerOffice, reasonRequired, "an office is required")
	}
}

func validDay(day string) bool {
	_, ok := parseDay(day)
	return ok
}

func parseDay(day string) (time.Time, bool) {
	if len(day) != len(time.DateOnly) {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil || parsed.Format(time.DateOnly) != day {
		return time.Time{}, false
	}
	return parsed, true
}
