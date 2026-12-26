package accounting_test

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestReadLiabilityHandoffRequested(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../api/testdata/handoff/liability_handoff_requested.json")
	if err != nil {
		t.Fatal(err)
	}
	request, err := accounting.ReadLiabilityHandoffRequested(raw)
	if err != nil || len(request.Entries) != 2 || !request.RefundVerifyHold {
		t.Fatalf("read handoff = %+v, %v", request, err)
	}
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		want   error
	}{
		{"unmarked", func(m map[string]any) { delete(m, "schema_id") }, domain.ErrMalformedPayload},
		{"wrong schema", func(m map[string]any) { m["schema_id"] = "Other" }, domain.ErrMalformedPayload},
		{"unsupported version", func(m map[string]any) { m["schema_version"] = 99 }, domain.ErrUnknownVersion},
		{"missing version", func(m map[string]any) { delete(m, "schema_version") }, domain.ErrMalformedPayload},
		{"missing flag", func(m map[string]any) { delete(m, "refund_verify_hold") }, domain.ErrMalformedPayload},
		{"missing lateness", func(m map[string]any) { delete(m, "lateness") }, domain.ErrMalformedPayload},
		{"null flag", func(m map[string]any) { m["lateness"].(map[string]any)["nil"] = nil }, domain.ErrMalformedPayload},
		{"missing date", func(m map[string]any) { delete(m, "filed_on") }, domain.ErrMalformedPayload},
		{"invalid time", func(m map[string]any) { m["filed_at"] = "invalid" }, domain.ErrMalformedPayload},
		{"empty entries", func(m map[string]any) { m["entries"] = []any{} }, domain.ErrMalformedPayload},
		{"incomplete entry", func(m map[string]any) { m["entries"] = []any{nil} }, domain.ErrMalformedPayload},
		{"additive field", func(m map[string]any) { m["extension"] = true }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var fields map[string]any
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			tc.change(fields)
			data, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := accounting.ReadLiabilityHandoffRequested(data); !errors.Is(err, tc.want) {
				t.Fatalf("read handoff error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestAccountingBuildsHandoffReplies(t *testing.T) {
	t.Parallel()
	const handoff = "HND-42"
	const post = "RET-8/v2/post/1"
	at := time.Date(2027, 2, 26, 11, 30, 5, 0, time.FixedZone("local", 7200))
	refs := []string{post}
	ack, err := accounting.BuildLiabilityHandoffAcknowledged(handoff, refs, "JRN-1", at)
	if err != nil {
		t.Fatal(err)
	}
	refs[0] = "changed"
	if !slices.Equal(ack.BusinessReferences, []string{post}) || ack.AcknowledgedAt != at.UTC() ||
		ack.Schema() != domain.VersionOne(ack.SchemaID) {
		t.Fatalf("acknowledgement = %+v", ack)
	}
	for _, invalid := range [][]string{nil, {post, post}, {"invalid"}, {"RET-8/v0/post/1"}} {
		if _, err := accounting.BuildLiabilityHandoffAcknowledged(handoff, invalid, "JRN-1", at); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("references %v: %v", invalid, err)
		}
	}
	if _, err := accounting.BuildLiabilityHandoffAcknowledged(handoff, []string{post}, "", at); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Errorf("missing journal: %v", err)
	}
	refusal, err := accounting.BuildLiabilityHandoffRefused(handoff, "reversal_target_not_posted")
	if err != nil || refusal.Schema() != domain.VersionOne(refusal.SchemaID) {
		t.Fatalf("refusal = %+v, %v", refusal, err)
	}
	if _, err := accounting.BuildLiabilityHandoffRefused(handoff, ""); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Errorf("missing reason: %v", err)
	}
}
