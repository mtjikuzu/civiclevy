package wiring

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const payoutAdapterTestKeyID = "payout-test-key"

func TestSoftwarePayoutSignerSignsAndVerifies(t *testing.T) {
	t.Parallel()
	seed := bytes.Repeat([]byte{0x33}, ed25519.SeedSize)
	signer, err := NewSoftwarePayoutSigner(payoutAdapterTestKeyID, seed)
	if err != nil {
		t.Fatal(err)
	}
	file := []byte("<Document/>")
	signed, err := signer.SignPayoutFile(t.Context(), file)
	if err != nil {
		t.Fatal(err)
	}
	if signed.KeyID != payoutAdapterTestKeyID || len(signed.Signature) != ed25519.SignatureSize ||
		!ed25519.Verify(signer.PublicKey(), file, signed.Signature) ||
		signer.KeyID() != payoutAdapterTestKeyID {
		t.Fatalf("signed = %+v key %x", signed, signer.PublicKey())
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := signer.SignPayoutFile(cancelled, file); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled sign = %v", err)
	}
	if _, err := signer.SignPayoutFile(t.Context(), nil); err == nil {
		t.Fatal("empty payout file was signed")
	}
	var nilSigner *SoftwarePayoutSigner
	if _, err := nilSigner.SignPayoutFile(t.Context(), file); err == nil ||
		nilSigner.PublicKey() != nil || nilSigner.KeyID() != "" {
		t.Fatal("nil software signer accepted")
	}
	for _, tc := range []struct {
		name, keyID string
		seed        []byte
	}{
		{"blank key id", " ", seed},
		{"short seed", payoutAdapterTestKeyID, []byte{1}},
	} {
		if _, err := NewSoftwarePayoutSigner(tc.keyID, tc.seed); err == nil {
			t.Errorf("%s: signer constructed", tc.name)
		}
	}
}

func TestFilePayoutChannelWritesOnceAndRepairsPartialFile(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "channel")
	channel, err := NewFilePayoutChannel(dir)
	if err != nil {
		t.Fatal(err)
	}
	file := []byte("<Document><MessageId>PBT-1</MessageId></Document>")
	sum := sha256.Sum256(file)
	handoff := paymentsmodule.PayoutHandoff{
		MessageID: "PBT-1", BatchReference: "PBT-1", File: file,
		FileSHA256: hex.EncodeToString(sum[:]),
	}
	if err := channel.HandOff(t.Context(), handoff); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "PBT-1.xml")
	first, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := channel.HandOff(t.Context(), handoff); err != nil {
		t.Fatal(err)
	}
	second, err := os.Stat(path)
	if err != nil || !second.ModTime().Equal(first.ModTime()) {
		t.Fatalf("repeated handoff rewrote held file: %v", err)
	}
	if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := channel.HandOff(t.Context(), handoff); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, file) {
		t.Fatalf("repaired file = %q, err %v", got, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "PBT-1.xml" {
		t.Fatalf("channel dir = %v, err %v", entries, err)
	}
}

func TestFilePayoutChannelRefusesInvalidHandoffs(t *testing.T) {
	t.Parallel()
	channel, err := NewFilePayoutChannel(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := []byte("<Document/>")
	sum := sha256.Sum256(file)
	digest := hex.EncodeToString(sum[:])
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	cases := []struct {
		name    string
		ctx     context.Context
		channel *FilePayoutChannel
		handoff paymentsmodule.PayoutHandoff
	}{
		{"nil channel", t.Context(), nil, paymentsmodule.PayoutHandoff{MessageID: "PBT-1", File: file}},
		{"cancelled", cancelled, channel, paymentsmodule.PayoutHandoff{
			MessageID: "PBT-1", File: file, FileSHA256: digest}},
		{"empty file", t.Context(), channel, paymentsmodule.PayoutHandoff{MessageID: "PBT-1"}},
		{"digest mismatch", t.Context(), channel, paymentsmodule.PayoutHandoff{
			MessageID: "PBT-1", File: file, FileSHA256: strings.Repeat("a", 64)}},
	}
	for _, id := range []string{"", ".", "..", "../escape", "PBT/1", "PBT 1"} {
		cases = append(cases, struct {
			name    string
			ctx     context.Context
			channel *FilePayoutChannel
			handoff paymentsmodule.PayoutHandoff
		}{"bad id " + id, t.Context(), channel,
			paymentsmodule.PayoutHandoff{MessageID: id, File: file, FileSHA256: digest}})
	}
	for _, tc := range cases {
		if err := tc.channel.HandOff(tc.ctx, tc.handoff); err == nil {
			t.Errorf("%s: handoff accepted", tc.name)
		}
	}
	if _, err := NewFilePayoutChannel(" "); err == nil {
		t.Fatal("blank channel directory accepted")
	}
	missing := &FilePayoutChannel{dir: filepath.Join(t.TempDir(), "missing")}
	if err := missing.HandOff(t.Context(), paymentsmodule.PayoutHandoff{
		MessageID: "PBT-1", File: file, FileSHA256: digest}); err == nil {
		t.Fatal("missing channel directory accepted")
	}
	blockedTarget, err := NewFilePayoutChannel(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(blockedTarget.dir, "PBT-1.xml"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := blockedTarget.HandOff(t.Context(), paymentsmodule.PayoutHandoff{
		MessageID: "PBT-1", File: file, FileSHA256: digest}); err == nil {
		t.Fatal("directory target accepted as held file")
	}
	noDigest, err := NewFilePayoutChannel(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := noDigest.HandOff(t.Context(), paymentsmodule.PayoutHandoff{
		MessageID: "PBT-1", File: file}); err != nil {
		t.Fatalf("handoff without digest = %v", err)
	}
	renameChannel, err := NewFilePayoutChannel(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(renameChannel.dir, "target.xml"), 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(renameChannel.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := writePayoutFileAtomically(root, "target.xml", file); err == nil {
		t.Fatal("atomic write replaced a directory")
	}
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFilePayoutChannel(blocked); err == nil {
		t.Fatal("file path accepted as channel directory")
	}
}

func TestResolvePayoutAdaptersUsesPackDefaultsAndEnvironment(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	signer, channel, err := resolvePayoutAdapters(pack, mapGetenv(nil))
	if err != nil || signer == nil || channel != nil {
		t.Fatalf("default adapters = %v %v %v", signer, channel, err)
	}
	software, ok := signer.(*SoftwarePayoutSigner)
	if !ok || software.KeyID() != pack.Credential.KeyID {
		t.Fatalf("default signer = %#v", signer)
	}
	dir := t.TempDir()
	seed := strings.Repeat("ab", ed25519.SeedSize)
	env := map[string]string{
		PayoutSigningSeedEnv:  seed,
		PayoutSigningKeyIDEnv: payoutAdapterTestKeyID,
		PayoutChannelDirEnv:   dir,
	}
	signer, channel, err = resolvePayoutAdapters(pack, mapGetenv(env))
	if err != nil {
		t.Fatal(err)
	}
	software, ok = signer.(*SoftwarePayoutSigner)
	if !ok || software.KeyID() != payoutAdapterTestKeyID {
		t.Fatalf("configured signer = %#v", signer)
	}
	fileChannel, ok := channel.(*FilePayoutChannel)
	if !ok || fileChannel.dir != dir {
		t.Fatalf("configured channel = %#v", channel)
	}
	if _, _, err := resolvePayoutAdapters(nil, mapGetenv(nil)); err == nil {
		t.Fatal("nil pack accepted")
	}
	if _, _, err := resolvePayoutAdapters(pack, mapGetenv(map[string]string{
		PayoutSigningSeedEnv: "not-hex",
	})); err == nil {
		t.Fatal("invalid signing seed accepted")
	}
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := resolvePayoutAdapters(pack, mapGetenv(map[string]string{
		PayoutChannelDirEnv: blocked,
	})); err == nil {
		t.Fatal("invalid channel directory accepted")
	}
}

func mapGetenv(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestPayoutChannelRestartsBeforeRename(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	temp := ".payout-handoff-" + rand.Text()
	for _, name := range []string{temp, "PBT-1.xml", ".payout-handoff-notes", ".payout-handoff-held.xml"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("held"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	channel, err := NewFilePayoutChannel(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, temp)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("abandoned temporary file survived restart: %v", err)
	}
	if err := channel.HandOff(t.Context(), paymentsmodule.PayoutHandoff{MessageID: "PBT-2", File: []byte("retry")}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 4 {
		t.Fatalf("channel after retry = %v, %v", entries, err)
	}
}

func TestPayoutCleanupExcludesLiveWriters(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := cleanPayoutTemps(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing channel: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := lockPayoutDirectory(root, syscall.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	if cleanup, err := lockPayoutDirectory(root, syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		if cleanup != nil {
			_ = cleanup.Close()
		}
		t.Fatalf("cleanup did not wait for the active writer: %v", err)
	}
	if err := storePayoutFile(root, "missing/batch.xml", []byte("retry")); err == nil {
		t.Fatal("confirmed an unsuccessful rename")
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if err := storePayoutFile(root, "batch.xml", []byte("retry")); err == nil {
		t.Fatal("confirmed without a directory lock")
	}
}
