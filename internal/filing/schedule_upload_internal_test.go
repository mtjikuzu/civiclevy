package filing

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

var f4jInternalInstant = time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)

func f4jCSVHeaderForTest(tin string) string {
	return "employee_tin,gross_remuneration,pension_deduction,paye_withheld\n" +
		tin + ",100.00,0.00,10.00\n"
}

func f4jInternalTINs(t *testing.T, pack *countrypack.Pack, count int) []string {
	t.Helper()
	rule := pack.TINRule()
	tins := make([]string, 0, count)
	for serial := int64(1); len(tins) < count; serial++ {
		tin, skipped, err := rule.Issue(serial)
		if err != nil {
			t.Fatalf("issue TIN for serial %d: %v", serial, err)
		}
		if !skipped {
			tins = append(tins, tin)
		}
	}
	return tins
}

func f4jInternalCSV(t *testing.T, pack *countrypack.Pack, count int) string {
	t.Helper()
	var builder strings.Builder
	builder.WriteString("employee_tin,gross_remuneration,pension_deduction,paye_withheld\n")
	for _, tin := range f4jInternalTINs(t, pack, count) {
		builder.WriteString(tin + ",100.00,0.00,10.00\n")
	}
	return builder.String()
}

func TestInsertStagedUploadRowsEmptyIsNoOp(t *testing.T) {
	t.Parallel()
	if err := insertStagedUploadRows(t.Context(), nil, "upload-empty", nil); err != nil {
		t.Fatalf("insertStagedUploadRows with no rows = %v, want nil", err)
	}
}

func f4jInternalService(t *testing.T) (*ReturnService, string) {
	t.Helper()
	st := openF3cInternalFilingStore(t)
	pack := f4gInternalPack(t)
	c := clock.NewFixedClock(f4jInternalInstant)
	svc := NewReturnService(st, pack, c)
	if _, err := st.Exec(t.Context(),
		`INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tin, tax_type, office, segment,
		  owner_principal, parent_state, state, effective_start, frequency,
		  fiscal_year_end, view_state, revision)
		 VALUES ('typereg-f4j', 'taxpayer-f4j', '000000001', 'paye', 'A', 'small',
		         'principal-owner', 'active', 'active', '2026-12-15',
		         'monthly', '12-31', $1, 1)`, ViewReady); err != nil {
		t.Fatalf("insert registration view: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, state)
		 VALUES ('ob-f4j-resume', 'typereg-f4j', 'paye_monthly', '2026-12-01',
		         '2027-01-01', '2027-01-01', '2027-01-15', '2027-01-15', 'open')`); err != nil {
		t.Fatalf("insert obligation: %v", err)
	}
	actor := auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
	opened, err := svc.Open(t.Context(), actor, "ob-f4j-resume")
	if err != nil {
		t.Fatalf("open return: %v", err)
	}
	return svc, opened.Reference
}

func TestF4jInternalJobResumesMidFileWithoutDuplicatingRows(t *testing.T) {
	t.Parallel()
	svc, returnRef := f4jInternalService(t)
	actor := auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
	accepted, err := svc.acceptScheduleUpload(t.Context(), actor, returnRef, scheduleUploadInput{
		scheduleCode: "paye_emp_list", fileName: "rows.csv", contentType: "text/csv",
		content: []byte(f4jInternalCSV(t, svc.pack, 250)),
	})
	if err != nil {
		t.Fatalf("accept upload: %v", err)
	}
	upload, err := svc.loadScheduleUploadRecord(t.Context(), svc.store, accepted.Reference)
	if err != nil {
		t.Fatalf("load upload: %v", err)
	}
	now := svc.clock.Now().UTC()
	lease, err := jobs.Claim(t.Context(), svc.store, svc.clock, jobs.Key{
		Job: ScheduleUploadJob, Scope: upload.reference,
		Window: upload.createdAt.UTC().Truncate(time.Microsecond),
	}, now)
	if err != nil || lease == nil {
		t.Fatalf("claim upload job = %v, %v", lease, err)
	}
	stop := errors.New("stop mid-file")
	err = lease.Run(t.Context(), func(ctx context.Context) error {
		return svc.processScheduleUpload(ctx, lease, upload.reference, func(page int) error {
			if page >= scheduleUploadPageSize {
				return stop
			}
			return nil
		})
	})
	if !errors.Is(err, stop) {
		t.Fatalf("stopped job error = %v, want %v", err, stop)
	}
	partial, _, err := svc.loadScheduleUploadAccess(t.Context(), svc.store, upload.reference)
	if err != nil {
		t.Fatalf("read partial upload: %v", err)
	}
	if partial.State != ScheduleUploadStateRunning ||
		partial.TotalRows != 250 || partial.ProcessedRows != scheduleUploadPageSize {
		t.Fatalf("partial upload = %+v, want running at row %d", partial, scheduleUploadPageSize)
	}
	if staged := f4jInternalRowCount(t, svc, upload.reference); staged != scheduleUploadPageSize {
		t.Fatalf("staged rows after stop = %d, want %d", staged, scheduleUploadPageSize)
	}
	resumed, err := svc.ProcessScheduleUpload(t.Context(), upload.reference)
	if err != nil {
		t.Fatalf("resume upload: %v", err)
	}
	if resumed.State != ScheduleUploadStateComplete ||
		resumed.ProcessedRows != 250 || resumed.TotalRows != 250 || resumed.IssueCount != 0 {
		t.Fatalf("resumed upload = %+v, want complete with 250 rows", resumed)
	}
	if staged := f4jInternalRowCount(t, svc, upload.reference); staged != 250 {
		t.Fatalf("staged rows after resume = %d, want 250", staged)
	}
	var distinct int
	if err := svc.store.QueryRow(t.Context(),
		`SELECT count(DISTINCT row_no) FROM schedule_upload_row WHERE upload = $1`,
		upload.reference).Scan(&distinct); err != nil {
		t.Fatalf("count distinct staged rows: %v", err)
	}
	if distinct != 250 {
		t.Fatalf("distinct staged row numbers = %d, want 250", distinct)
	}
	record, err := loadReturnRead(t.Context(), svc.store, returnRef)
	if err != nil {
		t.Fatalf("load return: %v", err)
	}
	content, err := decodeReturnDraftContent(record.draft.Content)
	if err != nil {
		t.Fatalf("decode draft: %v", err)
	}
	if len(content.Schedules["paye_emp_list"]) != 250 {
		t.Fatalf("draft schedule rows = %d, want 250", len(content.Schedules["paye_emp_list"]))
	}
}

func f4jInternalRowCount(t *testing.T, svc *ReturnService, uploadRef string) int {
	t.Helper()
	var count int
	if err := svc.store.QueryRow(t.Context(),
		`SELECT count(*) FROM schedule_upload_row WHERE upload = $1`, uploadRef).
		Scan(&count); err != nil {
		t.Fatalf("count staged upload rows: %v", err)
	}
	return count
}

func f4jInternalSchedule(t *testing.T) (*countrypack.Pack, countrypack.ReturnDefinition,
	countrypack.ReturnSchedule) {
	t.Helper()
	pack := f4gInternalPack(t)
	definition, found := pack.ReturnDefinition("paye_monthly", "2026-12-01")
	if !found {
		t.Fatal("reference pack has no paye_monthly definition")
	}
	schedule, found := findSchedule(definition, "paye_emp_list")
	if !found {
		t.Fatal("reference pack has no paye_emp_list schedule")
	}
	return pack, definition, schedule
}

func TestF4jInternalParsersAndHelpers(t *testing.T) {
	t.Parallel()
	pack, _, schedule := f4jInternalSchedule(t)
	tin := f4jInternalTINs(t, pack, 1)[0]
	if rows, err := parseScheduleUploadRows(schedule, draftImportFormatJSON,
		[]byte("\xef\xbb\xbf"+`[{"employee_tin":"`+tin+`","gross_remuneration":"100.00",`+
			`"paye_withheld":"10.00"}]`)); err != nil || len(rows) != 1 {
		t.Fatalf("JSON parser = %d rows, %v", len(rows), err)
	}
	if !strings.HasPrefix(scheduleUploadReference(), "upload-") || len(uploadDigest([]byte("x"))) != 64 {
		t.Fatal("upload reference or digest shape is wrong")
	}
}

func TestF4jInternalParseRefusesBadFiles(t *testing.T) {
	t.Parallel()
	_, _, schedule := f4jInternalSchedule(t)
	for _, tc := range []struct {
		name   string
		format string
		data   string
	}{
		{"unsupported format", "xml", "rows"},
		{"JSON not array", draftImportFormatJSON, `{}`},
		{"CSV unknown header", draftImportFormatCSV, "unknown\nx\n"},
		{"CSV blank header", draftImportFormatCSV, " \nvalue\n"},
		{"CSV duplicate header", draftImportFormatCSV,
			"employee_tin,employee_tin,gross_remuneration,paye_withheld\nA,B,1,1\n"},
		{"CSV missing required", draftImportFormatCSV, "employee_tin\nTIN-1\n"},
		{"CSV row width", draftImportFormatCSV,
			"employee_tin,gross_remuneration,paye_withheld\nTIN-1,100.00\n"},
	} {
		if _, err := parseScheduleUploadRows(schedule, tc.format, []byte(tc.data)); err == nil {
			t.Fatalf("%s parsing returned nil error", tc.name)
		}
	}
}

func TestF4jInternalRemapPointer(t *testing.T) {
	t.Parallel()
	if pointer, rowNo, ok := remapUploadRowPointer("/schedules/s/rows/", "/schedules/s/rows/2/x",
		[]int{4, 9}); !ok || rowNo != 9 || pointer != "/schedules/s/rows/9/x" {
		t.Fatalf("remapUploadRowPointer = %q %d %v", pointer, rowNo, ok)
	}
	for _, pointer := range []string{"/other/rows/1/x", "/schedules/s/rows/x/x", "/schedules/s/rows/9/x"} {
		if _, _, ok := remapUploadRowPointer("/schedules/s/rows/", pointer, []int{4, 9}); ok {
			t.Fatalf("remapUploadRowPointer accepted %q", pointer)
		}
	}
}

func TestF4jInternalStagesRowsAcrossPages(t *testing.T) {
	t.Parallel()
	pack, definition, schedule := f4jInternalSchedule(t)
	tin := f4jInternalTINs(t, pack, 1)[0]
	seen := make(map[string]int)
	first := json.RawMessage(`{"employee_tin":"` + tin + `","gross_remuneration":"100.00","paye_withheld":"10.00"}`)
	staged, issueCount, err := stageUploadRows(definition, schedule, pack,
		[]json.RawMessage{first}, 1, seen)
	if err != nil || issueCount != 0 || len(staged) != 1 ||
		staged[0].rowKey != tin || len(staged[0].issues) != 0 {
		t.Fatalf("stage first row = %+v issues=%d err=%v", staged, issueCount, err)
	}
	duplicate := json.RawMessage(`{"employee_tin":"` + tin + `","gross_remuneration":"100.00","paye_withheld":"10.00"}`)
	staged, issueCount, err = stageUploadRows(definition, schedule, pack,
		[]json.RawMessage{duplicate}, 101, seen)
	if err != nil || issueCount != 1 || len(staged) != 1 ||
		staged[0].issues[0].Pointer != "/schedules/paye_emp_list/rows/101/employee_tin" ||
		staged[0].issues[0].Reason != reasonDuplicateRowKey {
		t.Fatalf("duplicate across pages = %+v issues=%d err=%v", staged, issueCount, err)
	}
	staged, issueCount, err = stageUploadRows(definition, schedule, pack,
		[]json.RawMessage{json.RawMessage(`"not-an-object"`)}, 102, seen)
	if err != nil || issueCount != 1 || len(staged) != 1 ||
		staged[0].issues[0].Pointer != "/schedules/paye_emp_list/rows/102" ||
		staged[0].issues[0].Reason != reasonFieldWrongType {
		t.Fatalf("non-object row = %+v issues=%d err=%v", staged, issueCount, err)
	}
	if key := uploadRowKey(countrypack.ReturnSchedule{}, pack, nil); key != "" {
		t.Fatalf("uploadRowKey without key column = %q, want empty", key)
	}
	if key := uploadRowKey(schedule, pack, nil); key != "" {
		t.Fatalf("uploadRowKey without row = %q, want empty", key)
	}
	if key := uploadRowKey(schedule, pack, map[string]json.RawMessage{
		"employee_tin": json.RawMessage(`123`),
	}); key != "" {
		t.Fatalf("uploadRowKey with invalid text = %q, want empty", key)
	}
}

func TestF4jInternalUploadErrorHelpers(t *testing.T) {
	t.Parallel()
	upload, err := uploadPartError(multipartUpload{}, &http.MaxBytesError{Limit: 1})
	if err != nil || !upload.tooLarge {
		t.Fatalf("max-bytes part = %+v, %v; want tooLarge", upload, err)
	}
	upload, err = uploadPartError(multipartUpload{}, errors.New("broken"))
	var validation *ReturnValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 1 ||
		validation.Issues[0].Reason != reasonFileFormat || upload.tooLarge {
		t.Fatalf("broken part = %+v, %v; want file_format validation", upload, err)
	}
	uniqueErr := mapUploadInsertError(&pgconn.PgError{Code: "23505"},
		scheduleUploadRecord{returnRef: "return-1"})
	var conflict domain.ConflictError
	if !errors.As(uniqueErr, &conflict) ||
		conflict.Conflict().Reason != domain.ReasonUploadInProgress ||
		conflict.Conflict().Pointer != scheduleUploadsPointer {
		t.Fatalf("unique insert error = %v, want upload_in_progress conflict", uniqueErr)
	}
	otherErr := mapUploadInsertError(errors.New("boom"), scheduleUploadRecord{returnRef: "return-1"})
	if otherErr == nil || !strings.Contains(otherErr.Error(), "return-1") {
		t.Fatalf("other insert error = %v, want wrapped insert error", otherErr)
	}
}

func TestF4jInternalServiceErrors(t *testing.T) {
	t.Parallel()
	var nilService *ReturnService
	if _, err := nilService.ProcessScheduleUpload(t.Context(), "upload-x"); err == nil {
		t.Fatal("nil service ProcessScheduleUpload returned nil error")
	}
	if err := nilService.ProcessPendingScheduleUploads(t.Context()); err == nil {
		t.Fatal("nil service ProcessPendingScheduleUploads returned nil error")
	}
	svc, returnRef := f4jInternalService(t)
	if _, err := svc.ProcessScheduleUpload(t.Context(), "upload-missing"); err == nil {
		t.Fatal("missing upload ProcessScheduleUpload returned nil error")
	}
	actor := auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
	secondTIN := f4jInternalTINs(t, svc.pack, 2)[1]
	other, err := svc.acceptScheduleUpload(t.Context(), actor, returnRef, scheduleUploadInput{
		scheduleCode: "paye_emp_list", fileName: "rows.csv", contentType: "text/csv",
		content: []byte(f4jCSVHeaderForTest(secondTIN)),
	})
	if err != nil {
		t.Fatalf("accept pending upload: %v", err)
	}
	if err := svc.ProcessPendingScheduleUploads(t.Context()); err != nil {
		t.Fatalf("process pending uploads: %v", err)
	}
	view, err := svc.GetScheduleUpload(t.Context(), actor, other.Reference)
	if err != nil || view.State != ScheduleUploadStateComplete {
		t.Fatalf("pending upload = %+v, %v; want complete", view, err)
	}
}
