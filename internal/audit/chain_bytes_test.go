package audit

import (
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

// TestChainBytesMatchPinnedDigestsAfterMigration pins the chain bytes
// produced by the append trigger to the digests observed before the append
// statement was collapsed, so a faster append cannot change the chain format.
func TestChainBytesMatchPinnedDigestsAfterMigration(t *testing.T) {
	t.Parallel()
	db := storetest.NewRegistryAdmin(t)
	ctx := t.Context()
	if _, err := db.Exec(ctx, `INSERT INTO history_record
		(target, action, actor, office, recorded_at, outcome, channel, correlation_reference)
		VALUES ('t1','act','actor','A','2026-12-15T12:00:00Z','ok','service','req1'),
		       ('t2','act','actor','B','2026-12-15T12:00:00Z','ok','service','req2'),
		       ('t3','act','actor','C','2026-12-15T12:00:00Z','ok','service','req3')`); err != nil {
		t.Fatalf("insert history: %v", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO audit_record
		(actor, office, request_id, action, target, outcome, reason, recorded_at)
		VALUES ('actor','A','req','read','t1','success','p','2026-12-15T12:00:00Z')`); err != nil {
		t.Fatalf("insert audit: %v", err)
	}
	rows, err := db.Query(ctx,
		`SELECT encode(digest, 'hex') FROM audit_link ORDER BY position`)
	if err != nil {
		t.Fatalf("query audit links: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var digest string
		if err := rows.Scan(&digest); err != nil {
			t.Fatalf("scan audit link: %v", err)
		}
		got = append(got, digest)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate audit links: %v", err)
	}
	want := []string{
		"26ff7d8a564e33b410861619ed5dce35c7abf1fa5845831ecd86a0589393abb5",
		"0a230de4db85d7ed4aa05803b986d0585b248720c22f821ae9cc624128f1fe60",
		"76297edf84a167351427dfceec9fb88f650fef2e3cd7031f10dd722e40942dd8",
		"8728a8694ed1468ff1b48244f3276cce2aa73b890321833c45f03e0652f2341e",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("audit chain digests = %v, want %v", got, want)
	}
}
