package wiring

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"syscall"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

// Payout signing and channel configuration. An empty signing seed and key id
// fall back to the pack's software Ed25519 signing key. An empty channel
// directory leaves payout release unavailable until a channel is configured.
const (
	PayoutSigningSeedEnv  = "CIVICLEVY_PAYOUT_SIGNING_SEED"
	PayoutSigningKeyIDEnv = "CIVICLEVY_PAYOUT_SIGNING_KEY_ID"
	PayoutChannelDirEnv   = "CIVICLEVY_PAYOUT_CHANNEL_DIR"
)

// SoftwarePayoutSigner is the software Ed25519 implementation of the payout
// signer port. It signs the frozen file bytes and returns its key id.
type SoftwarePayoutSigner struct {
	keyID      string
	privateKey ed25519.PrivateKey
}

// NewSoftwarePayoutSigner builds the software signer from a key id and seed.
func NewSoftwarePayoutSigner(keyID string, seed []byte) (*SoftwarePayoutSigner, error) {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return nil, errors.New("payout signer: key id is required")
	}
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("payout signer: invalid Ed25519 seed")
	}
	key := ed25519.NewKeyFromSeed(append([]byte(nil), seed...))
	return &SoftwarePayoutSigner{keyID: keyID, privateKey: key}, nil
}

// SignPayoutFile signs one non-empty payout file with Ed25519.
func (s *SoftwarePayoutSigner) SignPayoutFile(ctx context.Context,
	file []byte,
) (paymentsmodule.SignedPayoutFile, error) {
	if s == nil || len(s.privateKey) != ed25519.PrivateKeySize {
		return paymentsmodule.SignedPayoutFile{}, errors.New("payout signer unavailable")
	}
	if err := ctx.Err(); err != nil {
		return paymentsmodule.SignedPayoutFile{}, err
	}
	if len(file) == 0 {
		return paymentsmodule.SignedPayoutFile{}, errors.New("payout signer: empty file")
	}
	return paymentsmodule.SignedPayoutFile{
		KeyID:     s.keyID,
		Signature: ed25519.Sign(s.privateKey, file),
	}, nil
}

// PublicKey returns the verification key for the software signer.
func (s *SoftwarePayoutSigner) PublicKey() ed25519.PublicKey {
	if s == nil || len(s.privateKey) != ed25519.PrivateKeySize {
		return nil
	}
	return append(ed25519.PublicKey(nil), s.privateKey.Public().(ed25519.PublicKey)...)
}

// KeyID returns the identifier stored with each signature.
func (s *SoftwarePayoutSigner) KeyID() string {
	if s == nil {
		return ""
	}
	return s.keyID
}

// FilePayoutChannel is the file-backed implementation of the payout channel
// port. It keeps one XML file per message id and confirms a repeated message
// without creating a second copy.
type FilePayoutChannel struct {
	dir string
}

// NewFilePayoutChannel prepares a channel directory for payout handoffs.
func NewFilePayoutChannel(dir string) (*FilePayoutChannel, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("payout channel: directory is required")
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("payout channel: create directory: %w", err)
	}
	if err := cleanPayoutTemps(dir); err != nil {
		return nil, fmt.Errorf("payout channel: clean directory: %w", err)
	}
	return &FilePayoutChannel{dir: dir}, nil
}

const payoutTempPrefix = ".payout-handoff-"

// rand.Text uses the base32 alphabet with at least 128 bits of entropy.
var payoutTempName = regexp.MustCompile(`^\.payout-handoff-[A-Z2-7]{26,}$`)

// Coordinate startup cleanup with writers across processes. Closing the
// directory, including on process death, releases its advisory lock.
func lockPayoutDirectory(root *os.Root, mode int) (*os.File, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), mode); err != nil {
		_ = dir.Close()
		return nil, err
	}
	return dir, nil
}

func cleanPayoutTemps(path string) error {
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	dir, err := lockPayoutDirectory(root, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && payoutTempName.MatchString(entry.Name()) {
			if err := root.Remove(entry.Name()); err != nil {
				return err
			}
		}
	}
	return dir.Sync()
}

// HandOff writes the message to the channel directory once. A message id the
// channel already holds with the same bytes is confirmed unchanged; a partial
// or differing file for the same id is replaced atomically.
func (c *FilePayoutChannel) HandOff(ctx context.Context,
	handoff paymentsmodule.PayoutHandoff,
) error {
	if c == nil || c.dir == "" {
		return errors.New("payout channel unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validPayoutMessageID(handoff.MessageID) {
		return errors.New("payout channel: invalid message id")
	}
	if len(handoff.File) == 0 {
		return errors.New("payout channel: empty file")
	}
	if err := payoutFileDigestMatches(handoff.File, handoff.FileSHA256); err != nil {
		return err
	}
	root, err := os.OpenRoot(c.dir)
	if err != nil {
		return fmt.Errorf("payout channel: open directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	return storePayoutFile(root, handoff.MessageID+".xml", handoff.File)
}

func storePayoutFile(root *os.Root, name string, data []byte) error {
	dir, err := lockPayoutDirectory(root, syscall.LOCK_SH)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	existing, err := root.ReadFile(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("payout channel: read held file: %w", err)
	}
	if !bytes.Equal(existing, data) {
		if err := writePayoutFileAtomically(root, name, data); err != nil {
			return err
		}
	}
	// A preceding attempt may have died after rename but before this sync.
	return dir.Sync()
}

func validPayoutMessageID(messageID string) bool {
	if messageID == "" || messageID == "." || messageID == ".." {
		return false
	}
	for i := range len(messageID) {
		ch := messageID[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.' {
			continue
		}
		return false
	}
	return true
}

func payoutFileDigestMatches(file []byte, digest string) error {
	if digest == "" {
		return nil
	}
	sum := sha256.Sum256(file)
	if hex.EncodeToString(sum[:]) != digest {
		return errors.New("payout channel: file digest does not match")
	}
	return nil
}

func writePayoutFileAtomically(root *os.Root, name string, data []byte) error {
	tempName := payoutTempPrefix + rand.Text()
	temp, err := root.OpenFile(tempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return fmt.Errorf("payout channel: create temporary file: %w", err)
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = root.Remove(tempName)
		}
	}()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("payout channel: write file: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("payout channel: sync file: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("payout channel: close file: %w", err)
	}
	if err := root.Rename(tempName, name); err != nil {
		return fmt.Errorf("payout channel: store file: %w", err)
	}
	renamed = true
	return nil
}

func resolvePayoutAdapters(pack *countrypack.Pack,
	getenv func(string) string,
) (paymentsmodule.PayoutSigner, paymentsmodule.PayoutChannel, error) {
	signer, err := resolvePayoutSigner(pack, getenv)
	if err != nil {
		return nil, nil, fmt.Errorf("configure Payments payout signer: %w", err)
	}
	channel, err := resolvePayoutChannel(getenv)
	if err != nil {
		return nil, nil, fmt.Errorf("configure Payments payout channel: %w", err)
	}
	return signer, channel, nil
}

func resolvePayoutSigner(pack *countrypack.Pack, getenv func(string) string,
) (paymentsmodule.PayoutSigner, error) {
	if pack == nil {
		return nil, errors.New("country pack unavailable")
	}
	seedHex := strings.TrimSpace(envOr(getenv, PayoutSigningSeedEnv, pack.Credential.SigningSeed))
	keyID := envOr(getenv, PayoutSigningKeyIDEnv, pack.Credential.KeyID)
	seed, err := hex.DecodeString(seedHex)
	if err != nil {
		return nil, errors.New("invalid signing seed")
	}
	return NewSoftwarePayoutSigner(keyID, seed)
}

func resolvePayoutChannel(getenv func(string) string) (paymentsmodule.PayoutChannel, error) {
	dir := strings.TrimSpace(envOr(getenv, PayoutChannelDirEnv, ""))
	if dir == "" {
		return nil, nil
	}
	return NewFilePayoutChannel(dir)
}
