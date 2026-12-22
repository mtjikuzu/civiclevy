package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const answers = "Ada\nLovelace\n1990-01-01\n000000001\nPROOF12345\n1 Main St\nTown\nNORTH\n12345\n+12345678\n6201\n50000.00\n0\nyes\n"

func invoke(dir, input string, args ...string) (string, error) {
	var out bytes.Buffer
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	err := run(append([]string{dir}, args...), strings.NewReader(input), &out, c)
	return out.String(), err
}

func kit(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "kit")
	if _, err := invoke(dir, "", "init", "officer-1", "A"); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDisconnectedOfficerMissingIdentityNamesFieldAndQueuesNothing(t *testing.T) {
	t.Parallel()
	dir := kit(t)
	for _, bad := range []string{"", "bad"} {
		_, err := invoke(dir, strings.Replace(answers, "000000001", bad, 1), "capture")
		if err == nil || !strings.Contains(err.Error(), "document_number") {
			t.Fatalf("identity error: %v", err)
		}
	}
	if out, err := invoke(dir, "", "status"); err != nil || out != "0 pending\n" {
		t.Fatal(out, err)
	}
}

func TestOfflineRestartRetainsOneEncryptedSignedMicroPacket(t *testing.T) {
	t.Parallel()
	dir := kit(t)
	out, err := invoke(dir, answers, "capture")
	if err != nil || !strings.Contains(out, "EXAMPLE-1") {
		t.Fatal(out, err)
	}
	if out, err = invoke(dir, "", "status"); err != nil || out != "1 pending\n" {
		t.Fatal(out, err)
	}
	queue := filepath.Join(dir, "queue")
	files, err := os.ReadDir(queue)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	path := filepath.Join(queue, files[0].Name())
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"Ada", "Lovelace", "000000001", "PROOF12345", "profile", "1 Main St"} {
		if bytes.Contains(data, []byte(value)) {
			t.Fatal("clear profile in queue")
		}
	}
	data[0] ^= 1
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = invoke(dir, "", "status"); err == nil {
		t.Fatal("accepted corrupted packet")
	}
}

func TestFieldKitRejectsInvalidSetupAndIncompleteCapture(t *testing.T) {
	t.Parallel()
	dir := kit(t)
	for _, args := range [][]string{nil, {"unknown"}, {"init", "officer", "unknown"}, {"init", "officer", "A"}} {
		if _, err := invoke(dir, "", args...); err == nil {
			t.Fatal(args)
		}
	}
	for _, input := range []string{"", strings.Replace(answers, "yes", "no", 1), strings.Replace(answers, "\n0\n", "\n1.2\n", 1), strings.Replace(answers, "50000.00", "bad", 1)} {
		if _, err := invoke(dir, input, "capture"); err == nil {
			t.Fatal("accepted invalid capture")
		}
	}
	if err := os.Remove(filepath.Join(dir, "queue")); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"capture", "status"} {
		if _, err := invoke(dir, answers, op); err == nil {
			t.Fatal("missing queue")
		}
	}
	if err := os.WriteFile(filepath.Join(dir, keyFile), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"capture", "status"} {
		if _, err := invoke(dir, answers, op); err == nil {
			t.Fatal("invalid key")
		}
	}
}

func TestSignatureBindsOfficerAndVersionedDraft(t *testing.T) {
	t.Parallel()
	dir := kit(t)
	if _, err := invoke(dir, answers, "capture"); err != nil {
		t.Fatal(err)
	}
	k, err := loadKeys(dir)
	if err != nil {
		t.Fatal(err)
	}
	queue := filepath.Join(dir, "queue")
	files, err := os.ReadDir(queue)
	if err != nil || len(files) != 1 {
		t.Fatal(err)
	}
	id := files[0].Name()
	sealed, err := os.ReadFile(filepath.Join(queue, id))
	if err != nil {
		t.Fatal(err)
	}
	aead, err := k.aead()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := aead.Open(nil, nil, sealed, []byte(id))
	if err != nil {
		t.Fatal(err)
	}
	var p packet
	if err = json.Unmarshal(signed[ed25519.SignatureSize:], &p); err != nil {
		t.Fatal(err)
	}
	if p.ID != id || p.Office != "A" || p.Officer != "officer-1" || p.Edition != "EXAMPLE-1" || p.Draft["profile"].(map[string]any)["family_name"] != "Lovelace" {
		t.Fatal("incorrect packet")
	}
	k.Seed[0] ^= 1
	data, err := json.Marshal(k)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, keyFile), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = invoke(dir, "", "status"); err == nil {
		t.Fatal("accepted wrong signing key")
	}
}
