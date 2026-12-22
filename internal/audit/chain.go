package audit

import (
	"context"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// ChainHead identifies a committed prefix. Retain it independently of the
// database to detect a restore or replacement of the entire suffix.
type ChainHead struct {
	Position int64
	Digest   [32]byte
}

// ReadChainHead captures the position and SHA-256 digest in one snapshot.
func ReadChainHead(ctx context.Context, db store.DBTX) (ChainHead, error) {
	var head ChainHead
	var digest []byte
	err := db.QueryRow(ctx, "SELECT position,digest FROM audit_head WHERE singleton").Scan(&head.Position, &digest)
	if err != nil {
		return ChainHead{}, fmt.Errorf("read audit head: %w", err)
	}
	if len(digest) != len(head.Digest) {
		return ChainHead{}, &BrokenLink{Position: head.Position}
	}
	head.Digest = [32]byte(digest)
	return head, nil
}

// BrokenLink reports the earliest unverifiable position without exposing data.
type BrokenLink struct{ Position int64 }

func (e *BrokenLink) Error() string {
	return fmt.Sprintf("broken audit link at position %d", e.Position)
}

// VerifyChain checks the archive checkpoint, retained prefix and current tip
// in one statement snapshot. Later commits may extend the retained prefix.
// Every link is recomputed from its source and the preceding stored digest.
// Taking the earliest mismatch also locates gaps before any later failures.
func VerifyChain(ctx context.Context, db store.DBTX, saved ChainHead) error {
	var broken *int64
	err := db.QueryRow(ctx, `
 WITH links AS (
   SELECT position, source, source_id, digest,
          lag(position,1,0::bigint) OVER w AS prior,
          lag(digest,1,decode(repeat('00',32),'hex')) OVER w AS previous
   FROM audit_link WINDOW w AS (ORDER BY position)
 ), tip AS (
   SELECT coalesce(max(position),0) AS last FROM audit_link
 ), anchors AS (
   SELECT $1::bigint AS position,$2::bytea AS digest
   UNION ALL SELECT position,digest FROM audit_checkpoint
   UNION ALL SELECT position,digest FROM audit_head
 ), failures AS (
   SELECT coalesce(prior+1,tip.last+1) AS broken
   FROM links FULL JOIN audit_source USING (source,source_id) CROSS JOIN tip
   WHERE position IS DISTINCT FROM prior+1 OR payload IS NULL OR prior IS NULL
      OR digest <> sha256(previous || int8send(position) || payload)
   UNION ALL
   SELECT least(a.position,tip.last+1)
   FROM anchors a CROSS JOIN tip LEFT JOIN audit_link l ON l.position=a.position
   WHERE a.digest IS DISTINCT FROM CASE WHEN a.position=0 THEN decode(repeat('00',32),'hex') ELSE l.digest END
   UNION ALL
   SELECT least(h.position,tip.last)+1 FROM tip LEFT JOIN audit_head h ON true
   WHERE h.position IS DISTINCT FROM tip.last
   UNION ALL
   SELECT 0 WHERE NOT EXISTS (SELECT FROM audit_checkpoint)
 )
 SELECT min(broken) FROM failures`, saved.Position, saved.Digest[:]).Scan(&broken)
	if err != nil {
		return fmt.Errorf("verify audit chain: %w", err)
	}
	if broken != nil {
		return &BrokenLink{Position: *broken}
	}
	return nil
}
