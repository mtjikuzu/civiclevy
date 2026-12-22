package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/micro"
)

func publicKey(dir string, out io.Writer) error {
	k, err := loadKeys(dir)
	if err != nil {
		return err
	}
	pub := ed25519.NewKeyFromSeed(k.Seed).Public().(ed25519.PublicKey)
	return json.NewEncoder(out).Encode(map[string]ed25519.PublicKey{k.Officer: pub})
}

var errOffline = errors.New("field service unavailable")

func synchronize(ctx context.Context, dir string, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sync", flag.ContinueOnError)
	base := flags.String("server", "", "trusted registry HTTPS origin")
	token := flags.String("principal", "", "synthetic maker token")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *token == "" || *base == "" {
		return errors.New("expected -server and -principal")
	}

	for {
		err := syncOnce(ctx, dir, *base, *token, out)
		if !errors.Is(err, errOffline) {
			return err
		}
		if _, err = fmt.Fprintln(out, "Waiting for connectivity. Retrying automatically."); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func syncOnce(ctx context.Context, dir, base, token string, out io.Writer) error {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !secureOrigin(u) {
		return errors.New("provide an HTTPS server or local demo address")
	}
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	endpoint := u.JoinPath("api/v1/parties/field-packets").String()
	return visitQueue(dir, func(root *os.Root, id string, signed []byte) error {
		ref, err := deliver(ctx, client, endpoint, token, id, signed)
		if err != nil {
			return err
		}
		if _, err = fmt.Fprintln(out, ref); err != nil {
			return err
		}
		return root.Remove(id)
	})
}

func secureOrigin(u *url.URL) bool {
	host := u.Hostname()
	return u.Scheme == "https" || u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")
}

func deliver(ctx context.Context, client *http.Client, endpoint, token, id string, signed []byte) (string, error) {
	body, _ := json.Marshal(micro.Envelope{Signed: signed})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	req.Header.Set(idempotency.HeaderKey, id)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", errOffline
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode >= 500:
		return "", errOffline
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return "", errors.New("stale or invalid signed packet; check the current form")
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("field packet refused (HTTP %d)", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", errOffline
	}
	return acknowledgedReference(data, id)
}

var draftReference = regexp.MustCompile(`^draft-[a-z2-7]+$`)

func acknowledgedReference(data []byte, id string) (string, error) {
	var receipt micro.Receipt
	if json.Unmarshal(data, &receipt) != nil || receipt.ID != id || !draftReference.MatchString(receipt.Reference) {
		return "", errors.New("invalid field acknowledgement")
	}
	return receipt.Reference, nil
}
