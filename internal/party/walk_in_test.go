package party

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func seedWalkInMandate(t *testing.T, s *testServer) {
	t.Helper()
	seedApprovedParty(t, s, "client")
	seedApprovedParty(t, s, "agent")
	_, err := s.store.Exec(t.Context(), `
 UPDATE party SET owner='principal-agent' WHERE reference='agent';
 INSERT INTO taxpayer(reference,party,tin,registered_on,status,created_at)
 VALUES ('client-tax','client','000000001','2026-01-01','active','2026-01-01'),
 ('agent-tax','agent','000000002','2026-01-01','active','2026-01-01');
 INSERT INTO representative_agent(reference,taxpayer,kind,state,pack_version,created_at)
 VALUES ('rep','agent-tax','tax_practitioner','verified','EXAMPLE-1','2026-01-01');
 INSERT INTO representative_mandate(reference,client,representative,representative_agent,kind,actions,
 valid_from,valid_until,state,granted_by,granted_at,accepted_by,accepted_at,pack_version,created_at,updated_at)
 VALUES ('mandate-bank','client-tax','agent-tax','rep','tax_practitioner','{walk_in_bank_change}',
 '2026-12-01','2027-01-01','accepted','principal-owner','2026-12-01','principal-agent','2026-12-01',
 'EXAMPLE-1','2026-12-01','2026-12-01')`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestE8dAssistedCaptureRequiresCurrentOwnerSignature(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	seedWalkInMandate(t, s)
	const drafts = "/api/v1/parties/drafts"
	payload := amendmentPayload(t, func(profile map[string]any) { profile["bank_reference"] = "BANKWALK0001" })
	payload["subject_party"] = "client"
	payload["walk_in"] = WalkInBank{Representative: "rep", Mandate: "mandate-bank"}
	create := func(status int) Draft {
		t.Helper()
		rec := s.request(t, tokenMakerA, "POST", drafts, mustJSON(t, payload), "")
		assertStatus(t, rec, status)
		if status != 201 {
			return Draft{}
		}
		return decodeDraft(t, rec)
	}
	create(403)
	if _, err := s.store.Exec(t.Context(), `UPDATE representative_mandate SET bank_signature_reference='stepup-proof' WHERE reference='mandate-bank'`); err != nil {
		t.Fatal(err)
	}
	draft := create(201)
	if draft.FieldPermissions == nil || draft.FieldPermissions.BankReferenceReadOnly {
		t.Fatal("signed mandate did not unlock capture")
	}
	if _, err := s.store.Exec(t.Context(), `UPDATE party SET owner='replacement' WHERE reference='client'`); err != nil {
		t.Fatal(err)
	}
	path := drafts + "/" + draft.Reference
	rec := s.request(t, tokenMakerA, "GET", path, "", "")
	assertStatus(t, rec, 200)
	if permissions := decodeDraft(t, rec).FieldPermissions; permissions == nil || !permissions.BankReferenceReadOnly {
		t.Fatal("previous owner's signature still accepted")
	}
	body := mustJSON(t, map[string]any{"revision": 1, "profile": payload["profile"]})
	assertStatus(t, s.request(t, tokenMakerA, "PUT", path, body, ""), 403)
}

func TestE8dUnboundDraftCannotAddBank(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	seedApprovedParty(t, s, "client")
	payload := amendmentPayload(t, nil)
	payload["subject_party"] = "client"
	const drafts = "/api/v1/parties/drafts"
	rec := s.request(t, tokenMakerA, "POST", drafts, mustJSON(t, payload), "")
	assertStatus(t, rec, 201)
	draft := decodeDraft(t, rec)
	profile := payload["profile"].(map[string]any)
	profile["bank_reference"] = "BANKWALK0002"
	body := mustJSON(t, map[string]any{"revision": 1, "profile": profile})
	assertStatus(t, s.request(t, tokenMakerA, "PUT", drafts+"/"+draft.Reference, body, ""), 403)
}

// A failed authority lookup must not become a negative result that permits
// saving an unbound capture or overwriting the original binding.
func TestE8dCaptureLookupErrorsPropagate(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	var closed pgx.Tx
	if err := s.store.WithTx(ctx, func(_ context.Context, tx pgx.Tx) error { closed = tx; return nil }); err != nil {
		t.Fatal(err)
	}
	d := Draft{Source: sourceAssisted, Purpose: PurposeProfileAmendment, SubjectParty: "client"}
	w := WalkInBank{Representative: "agent", Mandate: "mandate-bank"}
	if err := s.svc.refreshBankPermissions(ctx, closed, &d, false); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("read capture: %v", err)
	}
	if err := d.checkWalkInBank(ctx, closed, s.svc.pack, w, true, fixedInstant); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("authorize: %v", err)
	}
	d.FieldPermissions = &FieldPermissions{}
	if err := saveBankCapture(ctx, closed, d, w); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("save capture: %v", err)
	}
}

func TestE14rAssistedReplacementsPreserveMaskedFieldsAndRecheckAuthority(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	seedWalkInMandate(t, s)
	if _, err := s.store.Exec(t.Context(), `UPDATE representative_mandate SET bank_signature_reference='stepup-proof' WHERE reference='mandate-bank'`); err != nil {
		t.Fatal(err)
	}
	payload := amendmentPayload(t, nil)
	payload["subject_party"] = "client"
	payload["walk_in"] = WalkInBank{Representative: "rep", Mandate: "mandate-bank"}
	const drafts = "/api/v1/parties/drafts"
	rec := s.request(t, tokenMakerA, "POST", drafts, mustJSON(t, payload), "")
	assertStatus(t, rec, 201)
	draft := decodeDraft(t, rec)
	path := drafts + "/" + draft.Reference
	put := func(body string, status int) {
		t.Helper()
		assertStatus(t, s.request(t, tokenMakerA, "PUT", path, body, ""), status)
	}
	put(`{"revision":1,"assisted_edit":{}}`, 422)
	put(`{"revision":1,"profile":{},"assisted_edit":{"email":"test@example.test"}}`, 422)
	put(`{"revision":1,"assisted_edit":{"bank_reference":"BANKWALK0001","phone":"+12345679"}}`, 200)
	put(`{"revision":2,"assisted_edit":{"email":"new@example.test"}}`, 200)
	if _, err := s.store.Exec(t.Context(), `UPDATE representative_mandate SET bank_signature_reference='' WHERE reference='mandate-bank'`); err != nil {
		t.Fatal(err)
	}
	put(`{"revision":3,"assisted_edit":{"bank_reference":"BANKWALK0002"}}`, 403)
	stored, found, err := loadDraft(t.Context(), s.store, draft.Reference, false)
	if err != nil || !found || stored.Revision != 3 {
		t.Fatalf("expected saved revision 3: %v", err)
	}
	p := stored.Profile
	if *p.BankReference != "BANKWALK0001" || *p.Contact.Email != "new@example.test" || *p.Contact.Phone != "+12345679" || *p.GivenNames != "Ada" {
		t.Fatal("assisted edit lost protected values")
	}
}
