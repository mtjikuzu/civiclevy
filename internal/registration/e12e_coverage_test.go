package registration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

type e12eRow func(dest ...any) error

func (r e12eRow) Scan(dest ...any) error { return r(dest...) }

type e12eScriptedTx struct {
	pgx.Tx
	rows    []e12eRow
	execErr error
}

func (t *e12eScriptedTx) QueryRow(context.Context, string, ...any) pgx.Row {
	if len(t.rows) == 0 {
		return failingScanner{err: errors.New("unexpected query")}
	}
	row := t.rows[0]
	t.rows = t.rows[1:]
	return row
}

func (t *e12eScriptedTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	if t.execErr != nil {
		return pgconn.CommandTag{}, t.execErr
	}
	return pgconn.CommandTag{}, nil
}

func e12eAssign(dest []any, vals ...any) error {
	if len(dest) != len(vals) {
		return fmt.Errorf("dest %d vals %d", len(dest), len(vals))
	}
	for i, value := range vals {
		switch d := dest[i].(type) {
		case *string:
			*d = value.(string)
		case *int:
			*d = value.(int)
		case *time.Time:
			*d = value.(time.Time)
		case *[]byte:
			*d = value.([]byte)
		default:
			return fmt.Errorf("unsupported dest %T", dest[i])
		}
	}
	return nil
}

func e12ePartyRow(tin string) e12eRow {
	const owner, office, taxpayer, status = "principal-owner", "A", "tax-1", TaxpayerStatusActive
	return func(dest ...any) error {
		return e12eAssign(dest,
			"party-1", "app-1", "individual", owner, office, "small", "EXAMPLE-1", 1,
			"Ada Lovelace", fixedInstant, fixedInstant,
			taxpayer, "party-1", tin, "2026-01-01", status)
	}
}

func e12eStringRow(value string) e12eRow {
	return func(dest ...any) error { return e12eAssign(dest, value) }
}

func e12eLinkRequest(code string) CustomsCodeLinkRequest {
	return CustomsCodeLinkRequest{CustomsCode: ptrString(code)}
}

func TestE12eStoreScanAndErrorPaths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	boom := errors.New("boom")
	if _, _, err := scanActiveCustomsTraderCode(failingScanner{err: boom}); err == nil {
		t.Fatal("scanActiveCustomsTraderCode failing scanner = nil, want error")
	}
	if _, err := loadActiveCustomsCode(ctx, errDBTX{err: boom}, "taxpayer"); err == nil {
		t.Fatal("loadActiveCustomsCode failing DB = nil, want error")
	}
	if err := insertCustomsTraderCode(ctx, errDBTX{err: boom}, CustomsCodeLink{Reference: "r"}); err == nil {
		t.Fatal("insertCustomsTraderCode failing DB = nil, want error")
	}
}

func TestE12eAuthorizeAndAvailabilityScriptedErrors(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e12eSeparatePack(t))
	ctx := t.Context()
	boom := errors.New("boom")

	rowErr := func(_ ...any) error { return boom }
	if _, _, err := s.svc.authorizeCustomsCodeLink(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, ownerPrincipal, "000000002"); err == nil {
		t.Fatal("authorize load error = nil, want error")
	}
	lockErr := &e12eScriptedTx{rows: []e12eRow{
		e12ePartyRow("000000002"),
		rowErr,
	}}
	if _, _, err := s.svc.authorizeCustomsCodeLink(ctx, lockErr, ownerPrincipal, "000000002"); err == nil {
		t.Fatal("authorize lock error = nil, want error")
	}
	unlocked := &e12eScriptedTx{rows: []e12eRow{
		e12ePartyRow("000000002"),
		func(_ ...any) error { return pgx.ErrNoRows },
	}}
	if _, _, err := s.svc.authorizeCustomsCodeLink(ctx, unlocked, ownerPrincipal, "000000002"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("authorize missing lock after load = %v, want not found", err)
	}
	party := partyRecord{Reference: "party-1", Office: "A"}
	taxpayer := TaxpayerSummary{Reference: "tax-1"}
	if err := ensureCustomsCodeAvailable(ctx, &e12eScriptedTx{rows: []e12eRow{rowErr}}, party, taxpayer, "CC000001"); err == nil {
		t.Fatal("ensure by taxpayer query error = nil, want error")
	}
	if err := ensureCustomsCodeAvailable(ctx, &e12eScriptedTx{rows: []e12eRow{
		func(_ ...any) error { return pgx.ErrNoRows },
		rowErr,
	}}, party, taxpayer, "CC000001"); err == nil {
		t.Fatal("ensure by code query error = nil, want error")
	}
}

func TestE12eLinkRefusalValidationAndAuthorization(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e12eSeparatePack(t))
	ctx := t.Context()
	app := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace"))
	tin := app.Taxpayer.TIN

	if _, err := s.svc.LinkCustomsCode(ctx, auth.Principal{}, "req-empty", tin, e12eLinkRequest("CC000001")); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor link = %v, want forbidden", err)
	}
	if _, err := s.svc.LinkCustomsCode(ctx, ownerPrincipal, "req-bad-tin", "BAD", e12eLinkRequest("CC000001")); err == nil {
		t.Fatal("invalid TIN = nil, want validation error")
	} else {
		var validation *party.ValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("invalid TIN error = %v, want validation error", err)
		}
	}
	if _, err := s.svc.LinkCustomsCode(ctx, checkerAPrincipal, "req-forbidden", tin, e12eLinkRequest("CC000001")); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("checker link = %v, want forbidden", err)
	}
}

func TestE12eLinkAuditHistoryAndInsertFailures(t *testing.T) {
	t.Parallel()
	t.Run("history_failure", func(t *testing.T) {
		t.Parallel()
		s := newTestServerWithPack(t, e12eSeparatePack(t))
		app := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace"))
		installTriggerFailure(t, s.store, "e12e_fail_link_history", ActionCustomsCodeLinked)
		if _, err := s.svc.LinkCustomsCode(t.Context(), ownerPrincipal, "req-history", app.Taxpayer.TIN,
			e12eLinkRequest("CC000001")); err == nil {
			t.Fatal("history insert failure = nil, want error")
		}
	})
	t.Run("refusal_audit_failure", func(t *testing.T) {
		t.Parallel()
		s := newTestServerWithPack(t, e12eSeparatePack(t))
		cleanup := failRelation(t, s, "e12e_fail_refusal_audit", "audit_record", "INSERT")
		defer cleanup()
		if _, err := s.svc.LinkCustomsCode(t.Context(), ownerPrincipal, "req-audit", "000000002",
			e12eLinkRequest("BAD")); err == nil {
			t.Fatal("refusal audit failure = nil, want error")
		}
	})
	t.Run("unique_violation", func(t *testing.T) {
		t.Parallel()
		s := newTestServerWithPack(t, e12eSeparatePack(t))
		tin, _, err := s.pack.TINRule().Issue(2)
		if err != nil {
			t.Fatalf("issue TIN: %v", err)
		}
		tx := &e12eScriptedTx{
			rows: []e12eRow{
				e12ePartyRow(tin),
				e12eStringRow("tax-1"),
				e12eRow(func(_ ...any) error { return pgx.ErrNoRows }),
				e12eRow(func(_ ...any) error { return pgx.ErrNoRows }),
			},
			execErr: &pgconn.PgError{Code: "23505", Message: "forced unique"},
		}
		_, err = s.svc.linkCustomsCodeCore(t.Context(), tx, ownerPrincipal, "req-unique", tin,
			e12eLinkRequest("CC000001"), fixedInstant)
		if err == nil || !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("unique violation link error = %v, want conflict", err)
		}
	})
	t.Run("generic_insert_error_direct", func(t *testing.T) {
		t.Parallel()
		s := newTestServerWithPack(t, e12eSeparatePack(t))
		tin, _, err := s.pack.TINRule().Issue(2)
		if err != nil {
			t.Fatalf("issue TIN: %v", err)
		}
		tx := &e12eScriptedTx{
			rows: []e12eRow{
				e12ePartyRow(tin),
				e12eStringRow("tax-1"),
				e12eRow(func(_ ...any) error { return pgx.ErrNoRows }),
				e12eRow(func(_ ...any) error { return pgx.ErrNoRows }),
			},
			execErr: errors.New("insert failed"),
		}
		if _, err := s.svc.linkCustomsCodeCore(t.Context(), tx, ownerPrincipal, "req-insert", tin,
			e12eLinkRequest("CC000001"), fixedInstant); err == nil {
			t.Fatal("generic insert error = nil, want error")
		}
	})
	t.Run("generic_insert_failure", func(t *testing.T) {
		t.Parallel()
		s := newTestServerWithPack(t, e12eSeparatePack(t))
		app := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace"))
		cleanup := failRelation(t, s, "e12e_fail_customs_insert", "secondary_identifier", "INSERT")
		defer cleanup()
		if _, err := s.svc.LinkCustomsCode(t.Context(), ownerPrincipal, "req-insert", app.Taxpayer.TIN,
			e12eLinkRequest("CC000001")); err == nil {
			t.Fatal("generic insert failure = nil, want error")
		}
	})
}

func TestE12eHandlerBadBody(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e12eSeparatePack(t))
	app := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace"))
	rec := s.request(t, tokenOwner, http.MethodPost, e12eLinkPath(app.Taxpayer.TIN), "{", "")
	assertStatus(t, rec, http.StatusBadRequest)
}

func TestE12eEnquiryCustomsCodeErrorPaths(t *testing.T) {
	t.Parallel()
	t.Run("tin_target_code_query_error", func(t *testing.T) {
		t.Parallel()
		s := newTestServerWithPack(t, e12eSeparatePack(t))
		app := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace"))
		execR7bSQL(t, s, `ALTER TABLE customs_trader_code RENAME TO e12e_customs_trader_code_moved`)
		rec := s.request(t, tokenService, http.MethodGet, enquiryPath(EnquiryRecipientCustoms, app.Taxpayer.TIN), "", "")
		assertStatus(t, rec, http.StatusInternalServerError)
	})
	t.Run("pass_target_with_taxpayer", func(t *testing.T) {
		t.Parallel()
		s := newTestServerWithPack(t, e12eSeparatePack(t))
		member := r12cPassMember(t, s)
		rec := s.request(t, tokenService, http.MethodGet, enquiryPath(EnquiryRecipientCustoms, member.pass), "", "")
		assertStatus(t, rec, http.StatusOK)
	})
	t.Run("pass_target_code_query_error", func(t *testing.T) {
		t.Parallel()
		s := newTestServerWithPack(t, e12eSeparatePack(t))
		member := r12cPassMember(t, s)
		execR7bSQL(t, s, `ALTER TABLE customs_trader_code RENAME TO e12e_customs_trader_code_moved`)
		rec := s.request(t, tokenService, http.MethodGet, enquiryPath(EnquiryRecipientCustoms, member.pass), "", "")
		assertStatus(t, rec, http.StatusInternalServerError)
	})
}
