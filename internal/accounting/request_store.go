package accounting

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const requestFields = `id, request_reference, kind, state, coalesce(taxpayer_reference, ''), amount_minor, maker, revision, coalesce(voucher_number, ''),
	coalesce((SELECT reason FROM request_vote WHERE request_id=request.id
		AND request.state IN ('sent_back','rejected') ORDER BY id DESC LIMIT 1),'')`

// Taxpayer work follows the registration view on transfer. General ledger
// work stays with its originating office. A cancelled draft stays private.
const visibleRequest = `(maker = $1 OR state = 'pending_approval') AND ` + requestOffice

// Join the optional account once per registration. A nested EXISTS made
// PostgreSQL price an account search for every registration on every
// request, triggering JIT even for a queue containing one private draft.
const requestOffice = `((taxpayer_reference IS NULL AND office = $2) OR EXISTS (
		SELECT FROM registration_view v
		LEFT JOIN taxpayer_account a ON a.account_reference=request.payload->>'account_reference'
			AND a.registration_reference=v.registration_reference AND a.tax_type=v.tax_type
			AND a.taxpayer_reference=v.taxpayer_reference
		WHERE v.taxpayer_reference=request.taxpayer_reference AND v.office=$2
			AND (request.kind NOT IN ('adjustment','penalty','waiver','write_off','reinstatement','payment_extension','credit_reallocation','suspense_clearance','reversal')
				OR request.payload->>'account_reference' IS NULL OR a.account_reference IS NOT NULL)
		FOR SHARE OF v))`

func (s *Requests) scanRequest(row pgx.Row) (Request, error) {
	var r Request
	var minor int64
	err := row.Scan(&r.ID, &r.Reference, &r.Kind, &r.State, &r.Taxpayer, &minor, &r.Maker, &r.Revision, &r.VoucherNumber, &r.Reason, &r.Payload)
	if err != nil {
		return Request{}, err
	}
	amount, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, minor)
	if err != nil {
		return Request{}, err
	}
	r.Amount = amount.String()
	return r, nil
}

func (s *Requests) getRequest(ctx context.Context, tx pgx.Tx, p auth.Principal, ref, access string) (Request, error) {
	const selectRequest = `SELECT ` + requestFields + `, payload FROM request WHERE request_reference=$3 AND `
	query := selectRequest + visibleRequest
	switch access {
	case makeRequest:
		query = selectRequest + requestOffice + ` AND maker=$1 FOR UPDATE`
	case approveRequest:
		query = selectRequest + requestOffice + ` AND (state='pending_approval' OR EXISTS (
			SELECT FROM request_vote WHERE request_id=request.id AND actor=$1)) FOR UPDATE`
	}
	r, err := s.scanRequest(tx.QueryRow(ctx, query, p.ID, p.Office, ref))
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, domain.ErrNotFound
	}
	return r, err
}

const requestWorkSQL = `SELECT ` + requestFields + `, NULL::jsonb FROM request
		WHERE ` + visibleRequest + ` AND state IN ('draft','sent_back','pending_approval')
		AND ($3::bigint=0 OR id<$3) ORDER BY id DESC LIMIT 100`

func (s *Requests) work(ctx context.Context, tx pgx.Tx, p auth.Principal, before int64) ([]Request, error) {
	rows, err := tx.Query(ctx, requestWorkSQL, p.ID, p.Office, before)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Request, error) { return s.scanRequest(row) })
}

func (s *Requests) insertDraft(ctx context.Context, tx pgx.Tx, c requestChange) (Request, error) {
	row := tx.QueryRow(ctx, `INSERT INTO request (kind, taxpayer_reference, office, payload, amount_minor, maker, locks_taxpayer)
		SELECT $1, NULLIF($2,''), $3, $4, $5, $6, $7 WHERE $2='' OR EXISTS (
		SELECT FROM registration_view WHERE taxpayer_reference=$2 AND office=$3 FOR SHARE)
		RETURNING `+requestFields+`,payload`, c.kind, c.taxpayer, c.actor.Office, c.payload, c.amount, c.actor.ID,
		s.pack.Accounting.Locks.Covers(c.kind))
	r, err := s.scanRequest(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, domain.ErrNotFound
	}
	return r, err
}

func (s *Requests) updateRequest(ctx context.Context, tx pgx.Tx, r Request, c requestChange) (Request, error) {
	row := tx.QueryRow(ctx, `UPDATE request SET state=$3, revision=revision+1,
		payload=coalesce($4::jsonb,payload),
		amount_minor=CASE WHEN $4::jsonb IS NULL THEN amount_minor ELSE $5 END,
		voucher_number=coalesce(voucher_number, NULLIF($6,'')),
		pinned_schedule=coalesce($7::jsonb,pinned_schedule)
		WHERE id=$1 AND revision=$2 AND state=$8 RETURNING `+requestFields+`,payload`,
		r.ID, c.revision, c.next, c.payload, c.amount, r.VoucherNumber, c.schedule, r.State)
	updated, err := s.scanRequest(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, revisionConflict()
	}
	return updated, err
}

type storedDecision struct {
	Actor    domain.PrincipalID
	Level    string
	Decision string
}

func requestVotes(ctx context.Context, tx pgx.Tx, id int64) ([]storedDecision, error) {
	rows, err := tx.Query(ctx, `SELECT actor, level, decision FROM request_vote WHERE request_id=$1 ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[storedDecision])
}

func loadApproval(ctx context.Context, tx pgx.Tx, id int64) (pinnedApproval, error) {
	var pin pinnedApproval
	err := tx.QueryRow(ctx, `SELECT pinned_schedule FROM request WHERE id=$1`, id).Scan(&pin)
	return pin, err
}

func insertVote(ctx context.Context, tx pgx.Tx, id int64, level string, c requestChange) error {
	_, err := tx.Exec(ctx, `INSERT INTO request_vote(request_id,level,actor,decision,reason) VALUES($1,$2,$3,$4,$5)`, id, level, c.actor.ID, c.decision, c.reason)
	return err
}

// The upsert holds the series row until submission commits. A rollback
// undoes the increment, including the first insert for a new fiscal year.
func nextVoucher(ctx context.Context, tx pgx.Tx, year int, code string) (string, error) {
	var number int
	err := tx.QueryRow(ctx, `INSERT INTO voucher_counter (fiscal_year, type, last_number)
		VALUES ($1, $2, 1)
		ON CONFLICT (fiscal_year, type) DO UPDATE SET last_number=voucher_counter.last_number+1
		RETURNING last_number`, year, code).Scan(&number)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%02d%s%06d", year%100, code, number), nil
}
