package party

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/protected"
)

func TestOwnershipSnapshotRetainsProtectedValuesOnUnrelatedEdits(t *testing.T) {
	t.Parallel()
	key := protected.ProfileKey([]byte("synthetic"))
	input := Profile{ownership: []OwnershipParty{{Role: "director", FullName: "Synthetic Director", Identifier: "ID01", PEP: true}}}
	first := input
	if err := first.ProtectOwnership(key, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := first.StoredJSON()
	if err != nil || bytes.Contains(raw, []byte("Synthetic Director")) || bytes.Contains(raw, []byte("pep")) {
		t.Fatal("unsafe snapshot", err)
	}
	var stored Profile
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	for _, next := range []Profile{{}, input} {
		if err := next.ProtectOwnership(key, stored.OwnershipCipher); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first.OwnershipCipher, next.OwnershipCipher) {
			t.Fatal("unchanged snapshot was replaced")
		}
	}
	if err := input.ProtectOwnership(protected.ProfileKey([]byte("wrong")), stored.OwnershipCipher); err == nil {
		t.Fatal("corrupt prior snapshot accepted")
	}
}
