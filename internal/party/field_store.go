package party

import (
	"bytes"
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func claimPacket(ctx context.Context, tx pgx.Tx, id string, digest []byte, reference string) (string, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO field_packet(packet_id,digest,application) VALUES ($1,$2,$3) ON CONFLICT (packet_id) DO NOTHING`, id, digest, reference)
	if err != nil || tag.RowsAffected() == 1 {
		return reference, err
	}
	var stored []byte
	if err = tx.QueryRow(ctx, `SELECT digest,application FROM field_packet WHERE packet_id=$1`, id).Scan(&stored, &reference); err != nil {
		return "", err
	}
	if !bytes.Equal(stored, digest) {
		return "", domain.NewConflict(domain.ReasonFieldPacketConflict, "/packet_id", "field packet digest does not match")
	}
	return reference, nil
}
