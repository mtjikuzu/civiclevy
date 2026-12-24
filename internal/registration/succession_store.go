package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Lock both registrations in a stable order, including for reciprocal proposals.
func lockSuccessionParties(ctx context.Context, tx pgx.Tx, old, buyer string) error {
	var active int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM (
     SELECT reference FROM taxpayer WHERE reference IN ($1,$2) AND status='active'
     ORDER BY reference FOR UPDATE
 ) locked`, old, buyer).Scan(&active)
	if err != nil {
		return err
	}
	if active != 2 {
		return domain.NewConflict(domain.ReasonSuccessionStateRefused, "/taxpayer", "both predecessor and successor must be active")
	}
	return nil
}

func lockSuccessionAccount(ctx context.Context, tx pgx.Tx, taxpayer, reference string) (*string, error) {
	var fin *string
	err := tx.QueryRow(ctx, `SELECT fin FROM type_registration
 WHERE taxpayer=$1 AND reference=$2 AND state IN ($3,$4) FOR UPDATE`,
		taxpayer, reference, TypeRegistrationStateActive, TypeRegistrationStateSuspended).Scan(&fin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.NewConflict(domain.ReasonSuccessionStateRefused, "/type_registration", "active or suspended type registration is required")
	}
	return fin, err
}

func insertSuccession(ctx context.Context, tx pgx.Tx, r succession, old, pack string, now time.Time) error {
	tag, err := tx.Exec(ctx, `INSERT INTO business_succession
 (reference,predecessor,successor,predecessor_tin,predecessor_name,type_reference,kind,transaction_date,value,supporting_reference,pack_version,maker,recorded_at,
 predecessor_trading_name,predecessor_trading_names,predecessor_fin,going_concern)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17) ON CONFLICT (predecessor) DO NOTHING`,
		r.Reference, old, r.successor, r.PredecessorTIN, r.PredecessorName, r.TypeReference, r.Kind, r.TransactionDate, r.Value, r.SupportingReference, pack, r.maker, now,
		r.PredecessorTradingName, r.PredecessorTradingNames, r.PredecessorFIN, r.GoingConcern)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonSuccessionAlreadyApplied, "/succession", "predecessor already has a succession record")
	}
	return err
}

func loadSuccession(ctx context.Context, tx pgx.Tx, old, reference string) (succession, error) {
	var r succession
	err := tx.QueryRow(ctx, `SELECT s.reference,s.predecessor_tin,s.predecessor_name,s.successor,t.tin,s.type_reference,
 s.kind,to_char(s.transaction_date,'YYYY-MM-DD'),s.value::text,s.supporting_reference,s.maker,s.revision,
 s.predecessor_trading_name,s.predecessor_trading_names,s.predecessor_fin,s.going_concern
 FROM business_succession s JOIN taxpayer t ON t.reference=s.successor
 WHERE s.predecessor=$1 AND s.reference=$2 FOR UPDATE OF s`, old, reference).Scan(
		&r.Reference, &r.PredecessorTIN, &r.PredecessorName, &r.successor, &r.SuccessorTIN, &r.TypeReference, &r.Kind, &r.TransactionDate, &r.Value, &r.SupportingReference, &r.maker, &r.Revision,
		&r.PredecessorTradingName, &r.PredecessorTradingNames, &r.PredecessorFIN, &r.GoingConcern)
	if errors.Is(err, pgx.ErrNoRows) {
		return succession{}, domain.ErrNotFound
	}
	return r, err
}

func approveSuccession(ctx context.Context, tx pgx.Tx, r succession, old parentActionContext, checker domain.PrincipalID, status string, now time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE business_succession SET revision=revision+1,decided_by=$3,approved_at=$4
 WHERE reference=$1 AND revision=$2 AND decided_by IS NULL`, r.Reference, r.Revision, checker, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "succession was already decided")
	}
	tag, err = tx.Exec(ctx, `UPDATE taxpayer SET taken_over_by=$3,status=$4,revision=revision+1
 WHERE reference=$1 AND revision=$2 AND status='active' AND taken_over_by IS NULL`, old.taxpayer.Reference, old.revision, r.Reference, status)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "taxpayer state changed concurrently")
	}
	return nil
}
