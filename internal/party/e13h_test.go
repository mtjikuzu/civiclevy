package party

import (
	"encoding/json"
	"testing"
	"testing/fstest"

	"github.com/mtjikuzu/civiclevy/internal/external"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

func TestE13hBoundSnapshotPreservesOnlyVerifiedClaims(t *testing.T) {
	t.Parallel()
	svc := Service{pack: e12aPack(t), ownershipKey: protected.ProfileKey(nil)}
	claims := external.EIDClaims{Verified: true, Principal: "owner", Subject: "subject", GivenNames: "Ada", FamilyName: "Lovelace", Gender: "female", BirthDate: "1990-01-01", Citizenship: "HOME", VitalStatus: "alive", DocumentKind: "card", IssuingCountry: "HOME", DocumentNumber: "000000001", EvidenceToken: "PROOF12345"}
	data, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	svc.SetEID(external.LocalEID{Files: fstest.MapFS{"resident.json": {Data: data}}})
	var p Profile
	var issues issueList
	svc.bindEID(&p, "resident", "owner", kindIndividual, purposeFull, &issues)
	if len(issues) != 0 || !p.VerifiedEID() {
		t.Fatal(issues)
	}
	schema, _ := requirements(kindIndividual, purposeFull, p, svc.pack)
	if !schema.IdentityReviewWaived {
		t.Fatal(schema)
	}
	stored, err := p.StoredJSON()
	if err != nil {
		t.Fatal(err)
	}
	var snapshot Profile
	if err := json.Unmarshal(stored, &snapshot); err != nil {
		t.Fatal(err)
	}
	altered := Profile{Identity: &Identity{DocumentNumber: stringPtrForTest("000000002")}}
	if !e12aHasIssue(altered.PreserveEID(snapshot), pointerDocumentNumber, "read_only") {
		t.Fatal("accepted a substituted duplicate key")
	}
	svc.pack.Identity.EIDReference = "disabled"
	svc.bindEID(&Profile{}, "resident", "owner", kindIndividual, purposeFull, &issues)
	if !e12aHasIssue(issues, "/eid_assertion", "unverified") {
		t.Fatal(issues)
	}
}
