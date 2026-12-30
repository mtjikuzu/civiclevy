package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	refundInformationRequestTable = "payments.refund_information_request"
	refundInformationRequestCols  = `id,claim_reference,request_number,description,pause_id,
		requested_at,requested_by,pack_version,coalesce(evidence_sha256,''),responded_at,
		coalesce(responded_by,'')`
)

type storedRefundInformationRequest struct {
	ID             int64
	ClaimReference string
	Number         int
	Description    string
	PauseID        int64
	RequestedAt    time.Time
	RequestedBy    domain.PrincipalID
	PackVersion    string
	EvidenceSHA256 string
	RespondedAt    *time.Time
	RespondedBy    domain.PrincipalID
}

func scanRefundInformationRequest(row pgx.Row) (storedRefundInformationRequest, error) {
	var request storedRefundInformationRequest
	err := row.Scan(&request.ID, &request.ClaimReference, &request.Number, &request.Description,
		&request.PauseID, &request.RequestedAt, &request.RequestedBy, &request.PackVersion,
		&request.EvidenceSHA256, &request.RespondedAt, &request.RespondedBy)
	if err != nil {
		return storedRefundInformationRequest{}, err
	}
	request.RequestedAt = request.RequestedAt.UTC()
	if request.RespondedAt != nil {
		responded := request.RespondedAt.UTC()
		request.RespondedAt = &responded
	}
	return request, nil
}

func nextRefundInformationRequestNumber(ctx context.Context, tx pgx.Tx, claim string) (int, error) {
	var number int
	err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(request_number),0)+1
		FROM `+refundInformationRequestTable+` WHERE claim_reference=$1`, claim).Scan(&number)
	return number, err
}

func openRefundInformationRequestExists(ctx context.Context, tx pgx.Tx, claim string) (bool, error) {
	var open bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+refundInformationRequestTable+`
		WHERE claim_reference=$1 AND responded_at IS NULL)`, claim).Scan(&open)
	return open, err
}

func insertRefundInformationRequest(ctx context.Context, tx pgx.Tx,
	request storedRefundInformationRequest,
) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+refundInformationRequestTable+`
		(claim_reference, request_number, description, pause_id, requested_at,
		 requested_by, pack_version)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, request.ClaimReference, request.Number,
		request.Description, request.PauseID, request.RequestedAt,
		request.RequestedBy, request.PackVersion)
	return err
}

func loadRefundInformationRequestForUpdate(ctx context.Context, tx pgx.Tx,
	claim string, number int,
) (storedRefundInformationRequest, error) {
	request, err := scanRefundInformationRequest(tx.QueryRow(ctx, `SELECT `+
		refundInformationRequestCols+` FROM `+refundInformationRequestTable+`
		WHERE claim_reference=$1 AND request_number=$2 FOR UPDATE`, claim, number))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedRefundInformationRequest{}, domain.ErrNotFound
	}
	return request, err
}

func markRefundInformationRequestResponded(ctx context.Context, tx pgx.Tx,
	id int64, evidence string, actor domain.PrincipalID, at time.Time,
) error {
	tag, err := tx.Exec(ctx, `UPDATE `+refundInformationRequestTable+`
		SET evidence_sha256=$2, responded_at=$3, responded_by=$4
		WHERE id=$1 AND responded_at IS NULL`, id, evidence, at, actor)
	if err == nil && tag.RowsAffected() != 1 {
		return refundInformationRespondedError()
	}
	return err
}

func insertRefundClockPauseForRequest(ctx context.Context, tx pgx.Tx,
	claim, reason string, at time.Time,
) (int64, bool, error) {
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO `+refundClockPauseTable+`
		(claim_reference, reason, opened_at)
		VALUES ($1,$2,$3)
		ON CONFLICT (claim_reference, reason) WHERE closed_at IS NULL DO NOTHING
		RETURNING id`, claim, reason, at).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}
