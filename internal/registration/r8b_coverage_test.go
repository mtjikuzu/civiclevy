package registration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestR8bSegmentationStoreHelperErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()

	if _, found, err := loadCurrentSegmentation(ctx, s.store, "missing"); err != nil || found {
		t.Fatalf("loadCurrentSegmentation missing = %v, %v", found, err)
	}
	if _, found, err := loadSegmentationByRevision(ctx, s.store, "missing", 1); err != nil || found {
		t.Fatalf("loadSegmentationByRevision missing = %v, %v", found, err)
	}
	if _, err := loadSegmentationHistory(ctx, s.store, "missing"); err != nil {
		t.Fatalf("loadSegmentationHistory missing = %v, want nil error", err)
	}

	s.store.Close()
	if _, _, err := loadCurrentSegmentation(ctx, s.store, "missing"); err == nil {
		t.Fatal("loadCurrentSegmentation on closed store = nil, want error")
	}
	if _, _, err := loadSegmentationByRevision(ctx, s.store, "missing", 1); err == nil {
		t.Fatal("loadSegmentationByRevision on closed store = nil, want error")
	}
	if _, err := loadSegmentationHistory(ctx, s.store, "missing"); err == nil {
		t.Fatal("loadSegmentationHistory on closed store = nil, want error")
	}
}

func TestR8bSegmentationReadErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := completeIndividualProfile(t, s, microInformalProfile())
	tin := approved.Taxpayer.TIN
	ctx := t.Context()

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, segmentationPath(tin), nil)
	handler{svc: s.svc}.handleSegmentation(rec, req)
	assertStatus(t, rec, http.StatusUnauthorized)

	rec = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(ctx, http.MethodGet, segmentationRevisionPath(tin, 1), nil)
	handler{svc: s.svc}.handleSegmentationRevision(rec, req)
	assertStatus(t, rec, http.StatusUnauthorized)

	assertStatus(t, s.request(t, tokenAuditorA, http.MethodPost,
		segmentationRevisionPath(tin, 1), "", ""), http.StatusMethodNotAllowed)

	renameTable(t, s, "party", "party_moved")
	assertStatus(t, s.request(t, tokenAuditorA, http.MethodGet, segmentationPath(tin), "", ""),
		http.StatusInternalServerError)
	renameTable(t, s, "party_moved", "party")

	renameTable(t, s, "segmentation_decision", "segmentation_decision_moved")
	assertStatus(t, s.request(t, tokenAuditorA, http.MethodGet, segmentationPath(tin), "", ""),
		http.StatusInternalServerError)
	renameTable(t, s, "segmentation_decision_moved", "segmentation_decision")

	withTriggerFailure(t, s, "fail_r8b_segmentation_read", "audit_record", "protected_read", func() {
		assertStatus(t, s.request(t, tokenAuditorA, http.MethodGet, segmentationPath(tin), "", ""),
			http.StatusInternalServerError)
	})

	renameTable(t, s, "segmentation_decision", "segmentation_decision_moved")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet,
		"/api/v1/taxpayers/"+tin, "", ""), http.StatusInternalServerError)
}

func TestR8bAmendmentSegmentationErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	ctx := t.Context()
	completeIndividualProfile(t, s, microInformalProfile())

	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := s.svc.completeAmendment(ctx, tx,
			Application{Reference: "missing", Party: "missing", Office: "A", Revision: 1},
			"principal-checker-a", "", fixedInstant, "req-missing-amendment")
		return err
	}); err == nil {
		t.Fatal("completeAmendment with missing target = nil, want error")
	}

	amended := microInformalProfile()
	amended["annual_turnover"] = "10000000.00"
	amendment := createDraft(t, s, tokenOwner, "individual", "profile_amendment", amended)
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	execR7bSQL(t, s, `CREATE FUNCTION fail_r8b_amendment_segmentation() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		RAISE EXCEPTION 'forced amendment segmentation failure';
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_r8b_amendment_segmentation BEFORE INSERT ON segmentation_decision
	FOR EACH ROW EXECUTE FUNCTION fail_r8b_amendment_segmentation()`)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		approvePath(amendment.Reference), reviewApproveBody(t, 1), ""), http.StatusInternalServerError)
}
