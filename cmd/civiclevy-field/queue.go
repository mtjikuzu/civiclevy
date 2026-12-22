package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type keys struct {
	Officer, Office  string
	Seed, Encryption []byte
}

type packet struct {
	ID       string         `json:"id"`
	Officer  string         `json:"officer"`
	Office   string         `json:"office"`
	Edition  string         `json:"pack_version"`
	Captured time.Time      `json:"captured_at"`
	Draft    map[string]any `json:"draft"`
}

const keyFile = "officer.key"

func initialize(dir, officer, office string) error {
	parent, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	if err := parent.Mkdir(filepath.Base(dir), 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.Mkdir("queue", 0700); err != nil {
		return err
	}
	k := keys{officer, office, make([]byte, ed25519.SeedSize), make([]byte, 32)}
	rand.Read(k.Seed)
	rand.Read(k.Encryption)
	data, err := json.Marshal(k)
	if err != nil {
		return err
	}
	return persist(dir, keyFile, data)
}

func loadKeys(dir string) (keys, error) {
	var k keys
	root, err := os.OpenRoot(dir)
	if err != nil {
		return k, err
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(keyFile)
	if err != nil {
		return k, err
	}
	if json.Unmarshal(data, &k) != nil || len(k.Seed) != ed25519.SeedSize || len(k.Encryption) != 32 || k.Officer == "" || k.Office == "" {
		return keys{}, errors.New("invalid field keys")
	}
	return k, nil
}

func (k keys) aead() (cipher.AEAD, error) {
	block, err := aes.NewCipher(k.Encryption)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (k keys) enqueue(dir string, p packet) error {
	p.ID = rand.Text()
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	signature := ed25519.Sign(ed25519.NewKeyFromSeed(k.Seed), data)
	aead, err := k.aead()
	if err != nil {
		return err
	}
	// NewGCMWithRandomNonce requires an empty nonce and prepends a fresh random nonce.
	sealed := aead.Seal(nil, nil, append(signature, data...), []byte(p.ID)) // #nosec G407
	return persist(filepath.Join(dir, "queue"), p.ID, sealed)
}

// Publish only complete files and sync the directory entry before confirming.
func persist(dir, name string, data []byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	tmp := ".writing-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err = root.Rename(tmp, name); err != nil {
		return err
	}
	return d.Sync()
}

func status(dir string, out io.Writer) error {
	k, err := loadKeys(dir)
	if err != nil {
		return err
	}
	aead, err := k.aead()
	if err != nil {
		return err
	}
	pub := ed25519.NewKeyFromSeed(k.Seed).Public().(ed25519.PublicKey)
	queue := filepath.Join(dir, "queue")
	root, err := os.OpenRoot(queue)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	files, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	count := 0
	for _, file := range files {
		if strings.HasPrefix(file.Name(), ".writing-") {
			continue
		}
		sealed, err := root.ReadFile(file.Name())
		if err != nil {
			return err
		}
		signed, err := aead.Open(nil, nil, sealed, []byte(file.Name()))
		if err != nil || len(signed) <= ed25519.SignatureSize || !ed25519.Verify(pub, signed[ed25519.SignatureSize:], signed[:ed25519.SignatureSize]) {
			return errors.New("cannot verify queued packet")
		}
		count++
	}
	_, err = fmt.Fprintf(out, "%d pending\n", count)
	return err
}
