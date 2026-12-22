// Command civiclevy-field captures assisted micro registrations without a network.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/micro"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, clock.RealClock{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, in io.Reader, out io.Writer, c clock.Clock) error {
	usage := errors.New("usage: civiclevy-field DIRECTORY {init OFFICER OFFICE | capture | status | public-key | sync -server URL -principal TOKEN}")
	if len(args) < 2 {
		return usage
	}
	dir := args[0]
	if len(args) == 2 && args[1] == "status" {
		return status(dir, out)
	}

	if args[1] == "sync" {
		return synchronize(context.Background(), dir, args[2:], out)
	}
	if len(args) == 2 && args[1] == "public-key" {
		return publicKey(dir, out)
	}
	pack, err := countrypack.Default(c)
	if err != nil {
		return err
	}
	if len(args) == 4 && args[1] == "init" {
		return setupKit(dir, args[2], args[3], pack)
	}
	if len(args) != 2 || args[1] != "capture" {
		return usage
	}
	k, err := loadKeys(dir)
	if err != nil {
		return err
	}
	return k.capture(dir, in, out, c, pack)
}

func (k keys) capture(dir string, in io.Reader, out io.Writer, c clock.Clock, pack *countrypack.Pack) error {
	var err error
	scanner := bufio.NewScanner(in)
	if _, err := fmt.Fprintf(out, "Assisted micro registration · %s\n%s\n", pack.Edition, micro.Declaration); err != nil {
		return err
	}
	draft := micro.NewDraft()
	profile := draft["profile"].(map[string]any)
	for _, field := range micro.Fields(pack) {
		if err = answer(scanner, out, field, profile); err != nil {
			return err
		}
	}
	now := c.Now().UTC()
	if err = validate(profile, pack, now); err != nil {
		return err
	}
	if _, err := fmt.Fprint(out, "Confirm declaration and queue locally (yes/no)? "); err != nil {
		return err
	}
	if !scanner.Scan() || strings.TrimSpace(scanner.Text()) != "yes" {
		return errors.New("capture cancelled")
	}
	p := packet{Officer: k.Officer, Office: k.Office, Edition: pack.Edition, Captured: now, Draft: draft}
	if err = k.enqueue(dir, p); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "Saved offline. Pending synchronisation.")
	return err
}

func answer(scanner *bufio.Scanner, out io.Writer, f micro.Field, profile map[string]any) error {
	for _, choice := range f.Choices {
		if _, err := fmt.Fprintf(out, "%s  %s\n", choice.Code, choice.Label); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(out, "%s: ", f.Label); err != nil {
		return err
	}
	if !scanner.Scan() {
		return errors.New("incomplete capture")
	}
	value := strings.TrimSpace(scanner.Text())
	if value == "" {
		return fmt.Errorf("%s (%s) is required", f.Label, f.Key)
	}
	target := f.Target(profile)
	target[f.Key] = value
	if f.Key == micro.EmployeeCount {
		n, err := strconv.Atoi(value)
		if err != nil {
			return errors.New("enter a whole number of employees")
		}
		target[f.Key] = n
	}
	return nil
}

func validate(profile map[string]any, pack *countrypack.Pack, now time.Time) error {
	raw, err := json.Marshal(profile)
	if err != nil {
		return err
	}
	p, issues := party.ParseProfile(raw, pack)
	missing, invalid := party.CheckCompleteness("individual", "full", p, pack, now.Format(time.DateOnly))
	for _, issue := range slices.Concat(issues, missing, invalid) {
		return fmt.Errorf("%s: %s", issue.Pointer, issue.Detail)
	}
	return nil
}

func setupKit(dir, officer, office string, pack *countrypack.Pack) error {
	if strings.TrimSpace(officer) == "" || !slices.ContainsFunc(pack.Offices, func(o countrypack.Office) bool { return o.Code == office }) {
		return errors.New("provide an officer and a valid office code")
	}
	return initialize(dir, officer, office)
}
