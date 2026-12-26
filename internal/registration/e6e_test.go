package registration

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// Given 1 existing TIN with audit proof and no consent, when an independent
// supervisor adds VAT, then the authority source persists and 1 formal notice
// uses the existing TIN.
func TestE6eCase2ExistingTINAuditProofNoConsentAddsVAT(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	approvedAt := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	mc.Set(approvedAt)
	existing := approveBusiness(t, s, "000000082", "Liam", "Lima", "500000.00", []any{})
	existingTIN := existing.Taxpayer.TIN
	req := s.request(t, tokenMakerA, http.MethodPost, laterTaxTypesPath(existingTIN),
		mustJSON(t, map[string]any{
			"selections": []any{map[string]any{"type": "vat"}},
			"compulsory": map[string]any{
				"source": "audit", "evidence_reference": e6aEvidence, "statutory_start": "2026-04-01",
			},
		}), "")
	assertStatus(t, req, http.StatusOK)
	batch := decodeTypeBatch(t, req)
	ref := batch.Registrations[0].Reference

	approve := s.request(t, tokenSupervisor, http.MethodPost, typeActionPath(existingTIN, ref, "approve"), approveBody(t, 1), "")
	assertStatus(t, approve, http.StatusOK)
	approved := decodeTypeRegistration(t, approve)
	if approved.State != TypeRegistrationStateActive || approved.Compulsory == nil ||
		approved.Compulsory.Source != "audit" || approved.Compulsory.EvidenceReference != e6aEvidence {
		t.Fatalf("approved compulsory VAT = %+v", approved)
	}
	if got := scalarString(t, s.store,
		`SELECT compulsory_source || '|' || compulsory_evidence_reference || '|' || approved_by
		 FROM type_registration WHERE reference = $1`, ref); got != "audit|"+e6aEvidence+"|principal-supervisor-a" {
		t.Fatalf("persisted authority source = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT tin FROM taxpayer WHERE reference = $1`, existing.TaxpayerRef); got != existingTIN {
		t.Fatalf("existing TIN changed to %q, want %q", got, existingTIN)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionCompulsoryRegistrationNotice); got != 1 {
		t.Fatalf("formal notices = %d, want 1", got)
	}
	notice := e6aLoadEvent(t, s, outbox.ActionCompulsoryRegistrationNotice)
	if notice.Data.TIN != existingTIN || notice.Data.Recipient != "principal-owner" ||
		notice.Data.TaxType != "vat" || notice.Data.Reason != "audit" ||
		notice.Data.EffectiveDate != "2026-04-01" {
		t.Fatalf("formal notice = %+v, want existing TIN %s", notice, existingTIN)
	}
	startEvent := e6aLoadEvent(t, s, outbox.ActionFilingRegistrationStart)
	if startEvent.Data.TIN != existingTIN || startEvent.Data.EffectiveDate != "2026-04-01" {
		t.Fatalf("filing start event = %+v, want existing TIN %s", startEvent, existingTIN)
	}
}

func TestE6eCompulsoryApprovalStoreErrorPaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	boom := errors.New("boom")
	failingTx := &e12eScriptedTx{execErr: boom}
	if err := recordCompulsoryApplicationApproval(ctx, failingTx, "draft-1", "actor", fixedInstant); err == nil {
		t.Fatal("recordCompulsoryApplicationApproval failing tx = nil, want error")
	}
	if err := setTypeRegistrationApproval(ctx, failingTx, "typereg-1", "actor", nil); err == nil {
		t.Fatal("setTypeRegistrationApproval failing tx = nil, want error")
	}
	data := typeActionContext{
		partyInfo: partyRecord{Owner: "", Office: "A"},
		taxpayer:  TaxpayerSummary{Reference: "taxpayer-e6e", TIN: "12345678"},
		reg:       TypeRegistration{Compulsory: &CompulsoryRegistration{Source: "audit"}},
	}
	if err := s.svc.applyCompulsoryTypeApprovalEffects(ctx, failingTx, data, "actor", "req", "2026-04-01", fixedInstant); err == nil {
		t.Fatal("applyCompulsoryTypeApprovalEffects failing tx = nil, want error")
	}
}
