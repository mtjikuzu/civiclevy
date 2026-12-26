package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const requestFields = `id, request_reference, kind, state, coalesce(taxpayer_reference, ''), amount_minor, maker, revision,
	coalesce((SELECT reason FROM request_vote WHERE request_id=request.id
		AND request.state IN ('sent_back','rejected') ORDER BY id DESC LIMIT 1),'')`

// Taxpayer work follows the registration view on transfer. General ledger
// work stays with its originating office. A cancelled draft stays private.
const visibleRequest = `(maker = $1 OR state = 'pending_approval') AND ` + requestOffice
const requestOffice = `((taxpayer_reference IS NULL AND office = $2) OR EXISTS (
		SELECT FROM registration_view v WHERE v.taxpayer_reference = request.taxpayer_reference AND v.office = $2 FOR SHARE))`

func (s *Requests) scanRequest(row pgx.Row) (Request, error) {
	var r Request
	var minor int64
	err := row.Scan(&r.ID, &r.Reference, &r.Kind, &r.State, &r.Taxpayer, &minor, &r.Maker, &r.Revision, &r.Reason, &r.Payload)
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

func (s *Requests) getRequest(ctx context.Context, tx pgx.Tx, p auth.Principal, ref string, access string) (Request, error) {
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

func (s *Requests) work(ctx context.Context, tx pgx.Tx, p auth.Principal, before int64) ([]Request, error) {
	rows, err := tx.Query(ctx, `SELECT `+requestFields+`, NULL::jsonb FROM request
		WHERE `+visibleRequest+` AND state IN ('draft','sent_back','pending_approval')
		AND ($3::bigint=0 OR id<$3) ORDER BY id DESC LIMIT 100`, p.ID, p.Office, before)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Request, error) { return s.scanRequest(row) })
}

func (s *Requests) insertDraft(ctx context.Context, tx pgx.Tx, c requestChange) (Request, error) {
	row := tx.QueryRow(ctx, `INSERT INTO request (kind, taxpayer_reference, office, payload, amount_minor, maker)
		SELECT $1, NULLIF($2,''), $3, $4, $5, $6 WHERE $2='' OR EXISTS (
		SELECT FROM registration_view WHERE taxpayer_reference=$2 AND office=$3 FOR SHARE)
		RETURNING `+requestFields+`,payload`, c.kind, c.taxpayer, c.actor.Office, c.payload, c.amount, c.actor.ID)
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
		pinned_schedule=coalesce($6::jsonb,pinned_schedule)
		WHERE id=$1 AND revision=$2 AND state=$7 RETURNING `+requestFields+`,payload`,
		r.ID, c.revision, c.next, c.payload, c.amount, c.schedule, r.State)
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
