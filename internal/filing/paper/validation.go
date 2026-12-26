package paper

import (
	"fmt"
	"regexp"
	"slices"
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
	in.Document = strings.TrimSpace(in.Document)
	v := receiptValidator{pack: pack, today: todayDate}
	v.checkTIN(in.TIN)
	v.checkReturnType(in.ReturnType, in.PeriodStart)
	v.checkPeriodStart(in.PeriodStart)
	v.checkStampDate(in.StampDate)
	v.checkOffice(in.Office)
	v.checkAttachments(&in)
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

var attachmentDigestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (v *receiptValidator) checkAttachments(in *ReceiptInput) {
	normalized, seen := v.normalizeAttachments(in.Attachments)
	in.Attachments = normalized
	if v.pack == nil {
		return
	}
	definition, ok := v.pack.ReturnDefinition(in.ReturnType, in.PeriodStart)
	if !ok {
		return
	}
	v.checkAttachmentChecklist(definition, normalized, seen)
}

func (v *receiptValidator) normalizeAttachments(input AttachmentList,
) (AttachmentList, map[string]bool) {
	seen := make(map[string]bool, len(input))
	normalized := make(AttachmentList, 0, len(input))
	for _, item := range input {
		item.Code = strings.TrimSpace(item.Code)
		item.EvidenceReference = strings.TrimSpace(item.EvidenceReference)
		item.Digest = strings.TrimSpace(item.Digest)
		if item.Code == "" {
			v.add(pointerAttachments, reasonRequired, "an attachment code is required")
			continue
		}
		pointer := pointerAttachments + "/" + item.Code
		if seen[item.Code] {
			v.add(pointer, reasonMismatch, "attachment code appears more than once")
		} else {
			seen[item.Code] = true
			normalized = append(normalized, item)
		}
		v.checkAttachmentEvidence(pointer, item)
	}
	slices.SortFunc(normalized, func(a, b AttachmentInput) int {
		return strings.Compare(a.Code, b.Code)
	})
	return normalized, seen
}

func (v *receiptValidator) checkAttachmentChecklist(definition countrypack.ReturnDefinition,
	attachments AttachmentList, seen map[string]bool,
) {
	allowed := make(map[string]bool, len(definition.Attachments))
	for _, code := range definition.Attachments {
		allowed[code] = true
	}
	for _, item := range attachments {
		if !allowed[item.Code] {
			v.add(pointerAttachments+"/"+item.Code, reasonNotAllowed,
				"attachment is not on the return form checklist")
		}
	}
	if v.pack.Filing.Paper.IncompleteAttachments != countrypack.IncompleteAttachmentsRefuse {
		return
	}
	for _, code := range definition.Attachments {
		if !seen[code] {
			v.add(pointerAttachments+"/"+code, reasonAttachmentMissing,
				fmt.Sprintf("required attachment %s is missing from the return", code))
		}
	}
}

func (v *receiptValidator) checkAttachmentEvidence(pointer string, item AttachmentInput) {
	if item.EvidenceReference == "" {
		v.add(pointer+"/evidence_reference", reasonRequired,
			"an attachment evidence reference is required")
	}
	switch {
	case item.Digest == "":
		v.add(pointer+"/digest", reasonRequired, "an attachment digest is required")
	case !attachmentDigestPattern.MatchString(item.Digest):
		v.add(pointer+"/digest", reasonInvalidFormat,
			"attachment digest must be a lowercase SHA-256 digest")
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
