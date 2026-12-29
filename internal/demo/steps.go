package demo

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	pathRegistrations = "/api/v1/registrations/"
	pathReturns       = "/api/v1/returns/"
	pathTaxpayers     = "/api/v1/taxpayers/"
	approveSuffix     = "/approve"
	dayLayout         = "2006-01-02"

	statusDeregistered = "deregistered"

	homeCountry     = "HOME"
	keyRevision     = "revision"
	taxTypeVAT      = "vat"
	proofReference  = "TURNOVERPROOF"
	returnNetTax    = "15000.00"
	zeroAmount      = "0.00"
	closureEvidence = "CESS-DEMO-1"
)

type packAnswer struct {
	Name    string `json:"name"`
	Edition string `json:"edition"`
}

// checkReady waits for the service to report that every module's database is
// ready, then names the country pack it serves.
func (w *walk) checkReady(ctx context.Context) error {
	var lastErr error
	err := w.waitFor(ctx, "service readiness", func(ctx context.Context) (bool, error) {
		lastErr = w.do(ctx, request{method: http.MethodGet, path: "/readyz", want: http.StatusOK}, nil)
		return lastErr == nil, nil
	})
	if err != nil {
		return errors.Join(err, lastErr)
	}
	var pack packAnswer
	if err := w.do(ctx, request{method: http.MethodGet, path: "/api/v1/pack", as: asApplicant, want: http.StatusOK}, &pack); err != nil {
		return err
	}
	w.fact("Service", "ready at %s", w.baseURL)
	w.fact("Country pack", "%s (%s)", pack.Name, pack.Edition)
	return nil
}

type draftAnswer struct {
	Reference string `json:"reference"`
	State     string `json:"state"`
	Revision  int    `json:"revision"`
}

type taxpayerAnswer struct {
	Reference    string `json:"reference"`
	TIN          string `json:"tin"`
	Status       string `json:"status"`
	RegisteredOn string `json:"registered_on"`
}

type applicationAnswer struct {
	Reference string          `json:"reference"`
	State     string          `json:"state"`
	Taxpayer  *taxpayerAnswer `json:"taxpayer"`
}

// individualProfile is the fictional applicant the walkthrough registers.
func individualProfile() map[string]any {
	return map[string]any{
		"given_names": "Ada", "family_name": "Lovelace", "birth_date": "1990-01-01",
		"residence_status": "resident", "residence_country": homeCountry,
		"identity": map[string]any{
			"document_kind": "card", "issuing_country": homeCountry, "document_number": "000000001",
		},
		"evidence": map[string]any{"reference": "PROOF12345"},
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": "1 Main St", "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": homeCountry,
		}},
		"contact":           map[string]any{"email": "ada@example.test", "phone": "+12345678"},
		"economic_activity": true, "primary_sector": "6201",
		"annual_turnover": "100000.00", "employee_count": 3,
		"import_intent": false, "export_intent": true,
		"expected_refund": zeroAmount, "bank_reference": "BANKREF12345",
	}
}

// registerTaxpayer takes an application from draft to an approved taxpayer with
// a permanent TIN. The applicant and the independent checker are different
// principals, as the registry requires.
func (w *walk) registerTaxpayer(ctx context.Context) error {
	if err := w.setClock(ctx, registrationInstant); err != nil {
		return fmt.Errorf("set the demonstration clock: %w", err)
	}
	w.fact("Demo date", "%s", registrationInstant.Format("2 January 2006"))

	var draft draftAnswer
	err := w.do(ctx, request{
		method: http.MethodPost, path: "/api/v1/parties/drafts", as: asApplicant, want: http.StatusCreated,
		body: map[string]any{"kind": "individual", "purpose": "full", "profile": individualProfile()},
	}, &draft)
	if err != nil {
		return err
	}
	w.fact("Applicant", "Ada Lovelace (synthetic), draft %s", draft.Reference)

	proof := base64.StdEncoding.EncodeToString([]byte("%PDF-1.7\nsynthetic turnover proof\n%%EOF"))
	evidencePath := "/api/v1/parties/drafts/" + draft.Reference + "/evidence"
	err = w.do(ctx, request{
		method: http.MethodPost, path: evidencePath, as: asApplicant, want: http.StatusCreated,
		body: map[string]any{
			keyRevision: draft.Revision, "reference": proofReference,
			"media_type": "application/pdf", "content": proof,
		},
	}, nil)
	if err != nil {
		return err
	}
	err = w.do(ctx, request{
		method: http.MethodPost, path: evidencePath + "/" + proofReference, as: asChecker, want: http.StatusOK,
		body: map[string]any{keyRevision: draft.Revision, "version": 1, "action": "verify"},
	}, nil)
	if err != nil {
		return err
	}
	w.fact("Evidence", "proof of turnover attached, then verified by an independent checker")
	w.fact("", "(the demo's malware scanner is a stand-in that passes every file)")

	var submitted applicationAnswer
	err = w.do(ctx, request{
		method: http.MethodPost, path: pathRegistrations + draft.Reference + "/submit",
		as: asApplicant, want: http.StatusOK, body: map[string]any{keyRevision: draft.Revision},
	}, &submitted)
	if err != nil {
		return err
	}
	if err := expect("submitted application state", submitted.State, "submitted"); err != nil {
		return err
	}

	var approved applicationAnswer
	err = w.do(ctx, request{
		method: http.MethodPost, path: pathRegistrations + draft.Reference + approveSuffix,
		as: asChecker, want: http.StatusOK, body: map[string]any{keyRevision: draft.Revision},
	}, &approved)
	if err != nil {
		return err
	}
	if err := expect("approved application state", approved.State, "completed"); err != nil {
		return err
	}
	if approved.Taxpayer == nil || approved.Taxpayer.TIN == "" {
		return errors.New("the approved application carries no taxpayer and no TIN")
	}
	if err := expect("taxpayer status", approved.Taxpayer.Status, "active"); err != nil {
		return err
	}
	w.tin, w.taxpayer = approved.Taxpayer.TIN, approved.Taxpayer.Reference
	w.fact("Approved", "application %s is %s", approved.Reference, approved.State)
	w.fact("TIN", "%s (permanent taxpayer number)", w.tin)
	w.fact("Status", "%s since %s", approved.Taxpayer.Status, approved.Taxpayer.RegisteredOn)
	return nil
}

type registrationAnswer struct {
	Reference      string `json:"reference"`
	Type           string `json:"type"`
	State          string `json:"state"`
	FIN            string `json:"fin"`
	EffectiveStart string `json:"effective_start"`
	Frequency      string `json:"frequency"`
}

type taxTypeBatch struct {
	Registrations []registrationAnswer `json:"registrations"`
}

// activateVAT requests VAT as the taxpayer and approves it as the checker, then
// waits for Filing to learn about the new registration.
func (w *walk) activateVAT(ctx context.Context) error {
	day := registrationInstant.Format(dayLayout)
	var batch taxTypeBatch
	err := w.do(ctx, request{
		method: http.MethodPost, path: pathTaxpayers + w.tin + "/tax-types", as: asApplicant, want: http.StatusOK,
		body: map[string]any{"selections": []any{
			map[string]any{"type": taxTypeVAT, "requested_start": day, "voluntary": true},
		}},
	}, &batch)
	if err != nil {
		return err
	}
	if len(batch.Registrations) != 1 || batch.Registrations[0].Type != taxTypeVAT {
		return fmt.Errorf("requested VAT answered %+v, want one VAT registration", batch.Registrations)
	}
	pending := batch.Registrations[0]
	w.fact("Requested", "VAT registration %s is %s", pending.Reference, pending.State)

	var active registrationAnswer
	err = w.do(ctx, request{
		method: http.MethodPost, path: pathTaxpayers + w.tin + "/tax-types/" + pending.Reference + approveSuffix,
		as: asChecker, want: http.StatusOK, body: map[string]any{keyRevision: 1},
	}, &active)
	if err != nil {
		return err
	}
	if err := expect("VAT registration state", active.State, "active"); err != nil {
		return err
	}
	w.vat = active.Reference
	w.fact("Approved", "VAT registration %s is %s from %s", active.Reference, active.State, active.EffectiveStart)
	w.fact("VAT number", "%s, returns %s", active.FIN, active.Frequency)

	// Filing hears about the registration through background delivery. Its
	// daily work claims the day it first runs, so it must find the registration
	// before the demo clock moves.
	return w.waitFor(ctx, "Filing to receive the VAT registration", func(ctx context.Context) (bool, error) {
		err := w.do(ctx, request{
			method: http.MethodGet, path: pathRegistrations + w.vat + "/obligations",
			as: asApplicant, want: http.StatusOK,
		}, nil)
		if isStatus(err, http.StatusConflict) {
			return false, nil
		}
		return err == nil, err
	})
}

type obligationAnswer struct {
	Reference        string `json:"reference"`
	ReturnType       string `json:"return_type"`
	State            string `json:"state"`
	PeriodStart      string `json:"period_start"`
	PeriodEnd        string `json:"period_end"`
	EffectiveDueDate string `json:"effective_due_date"`
}

type obligationPage struct {
	Obligations []obligationAnswer `json:"obligations"`
}

// openObligation moves the demo clock past the end of the first VAT period and
// runs the daily work, which is what opens the period for filing.
func (w *walk) openObligation(ctx context.Context) error {
	if err := w.setClock(ctx, filingInstant); err != nil {
		return fmt.Errorf("set the demonstration clock: %w", err)
	}
	w.fact("Demo date", "%s (the first VAT period has now closed)", filingInstant.Format("2 January 2006"))
	err := w.do(ctx, request{
		method: http.MethodPost, path: "/api/v1/due-work", as: asService, want: http.StatusOK, body: map[string]any{},
	}, nil)
	if err != nil {
		return err
	}
	query := url.Values{"state": {"open"}}.Encode()
	var open obligationAnswer
	err = w.waitFor(ctx, "the VAT obligation to open", func(ctx context.Context) (bool, error) {
		var page obligationPage
		err := w.do(ctx, request{
			method: http.MethodGet, path: pathRegistrations + w.vat + "/obligations?" + query,
			as: asApplicant, want: http.StatusOK,
		}, &page)
		if err != nil || len(page.Obligations) == 0 {
			return false, err
		}
		open = page.Obligations[0]
		return true, nil
	})
	if err != nil {
		return err
	}
	w.obligation, w.dueDate = open.Reference, open.EffectiveDueDate
	w.fact("Obligation", "%s return for the period starting %s", open.ReturnType, open.PeriodStart)
	w.fact("Due", "%s", open.EffectiveDueDate)
	return nil
}

type returnAnswer struct {
	Reference string `json:"reference"`
	Currency  string `json:"currency"`
	Revision  int    `json:"revision"`
}

type validationAnswer struct {
	Issues   []any             `json:"issues"`
	Warnings []any             `json:"warnings"`
	Computed map[string]string `json:"computed"`
}

type receiptAnswer struct {
	Serial  string `json:"serial"`
	FiledOn string `json:"filed_on"`
}

type versionAnswer struct {
	Version int            `json:"version"`
	State   string         `json:"state"`
	FiledOn string         `json:"filed_on"`
	Receipt *receiptAnswer `json:"receipt"`
}

// fileReturn opens, fills, checks and submits the return, then waits for the
// ledger to post the tax it declares.
func (w *walk) fileReturn(ctx context.Context) error {
	var ret returnAnswer
	err := w.do(ctx, request{
		method: http.MethodPost, path: "/api/v1/obligations/" + w.obligation + "/returns",
		as: asApplicant, want: http.StatusCreated,
	}, &ret)
	if err != nil {
		return err
	}
	w.currency = ret.Currency
	fields := map[string]any{
		"box_01_std_sales": "250000.00", "box_02_output_vat": "25000.00",
		"box_03_input_vat": "9000.00", "box_04_import_vat": "1000.00", "box_05_net_tax_due": returnNetTax,
	}
	err = w.do(ctx, request{
		method: http.MethodPut, path: pathReturns + ret.Reference + "/draft", as: asApplicant,
		want: http.StatusOK, body: map[string]any{keyRevision: ret.Revision, "fields": fields},
	}, nil)
	if err != nil {
		return err
	}
	var checked validationAnswer
	err = w.do(ctx, request{
		method: http.MethodPost, path: pathReturns + ret.Reference + "/validation", as: asApplicant,
		want: http.StatusOK, body: map[string]any{},
	}, &checked)
	if err != nil {
		return err
	}
	if len(checked.Issues) > 0 {
		return fmt.Errorf("the draft return has blocking issues: %v", checked.Issues)
	}
	w.fact("Draft", "return %s saved and checked, no issues", ret.Reference)
	w.fact("Net tax due", "%s %s (computed by the service)", checked.Computed["box_05_net_tax_due"], w.currency)

	var filed versionAnswer
	err = w.do(ctx, request{
		method: http.MethodPost, path: pathReturns + ret.Reference + "/submission", as: asApplicant,
		key: "demo-file-return", want: http.StatusCreated, body: map[string]any{"acknowledged_warnings": []string{}},
	}, &filed)
	if err != nil {
		return err
	}
	if filed.Receipt == nil || filed.Receipt.Serial == "" {
		return errors.New("the submitted return carries no signed receipt")
	}
	w.fact("Filed", "version %d on %s, receipt %s", filed.Version, filed.FiledOn, filed.Receipt.Serial)

	var posted versionAnswer
	err = w.waitFor(ctx, "Accounting to post the return", func(ctx context.Context) (bool, error) {
		err := w.do(ctx, request{
			method: http.MethodGet, path: fmt.Sprintf("/api/v1/returns/%s/versions/%d", ret.Reference, filed.Version),
			as: asApplicant, want: http.StatusOK,
		}, &posted)
		return err == nil && posted.State == "posted", err
	})
	if err != nil {
		return err
	}
	w.fact("Return state", "%s (the ledger has recorded the liability)", posted.State)
	return nil
}

type accountAnswer struct {
	Registration string `json:"registration_reference"`
	Currency     string `json:"currency"`
	Amount       string `json:"amount"`
	Kind         string `json:"kind"`
	NotYetDue    string `json:"not_yet_due"`
}

type balanceAnswer struct {
	Accounts []accountAnswer `json:"accounts"`
	Balance  string          `json:"balance"`
}

// account reads the taxpayer's ledger balance and returns the VAT account.
func (w *walk) account(ctx context.Context) (accountAnswer, error) {
	var balance balanceAnswer
	err := w.do(ctx, request{
		method: http.MethodGet, path: pathTaxpayers + w.taxpayer + "/account-balance",
		as: asAccounting, want: http.StatusOK,
	}, &balance)
	if err != nil {
		return accountAnswer{}, err
	}
	for _, account := range balance.Accounts {
		if account.Registration == w.vat {
			return account, nil
		}
	}
	return accountAnswer{}, fmt.Errorf("the ledger names no account for %s", w.vat)
}

// waitForAccount polls the VAT account until settled accepts it. The ledger
// answers 503 while it is busy posting, which only means ask again.
func (w *walk) waitForAccount(ctx context.Context, what string, settled func(accountAnswer) bool) (accountAnswer, error) {
	var account accountAnswer
	err := w.waitFor(ctx, what, func(ctx context.Context) (bool, error) {
		var err error
		account, err = w.account(ctx)
		if isStatus(err, http.StatusServiceUnavailable) {
			return false, nil
		}
		return err == nil && settled(account), err
	})
	return account, err
}

// readBalanceBeforePayment shows the declared tax sitting in the ledger as
// posted but not yet due.
func (w *walk) readBalanceBeforePayment(ctx context.Context) error {
	account, err := w.waitForAccount(ctx, "the ledger to show the posted tax", func(a accountAnswer) bool {
		return a.NotYetDue == returnNetTax
	})
	if err != nil {
		return err
	}
	w.fact("Posted, not yet due", "%s %s (falls due on %s)", account.NotYetDue, account.Currency, w.dueDate)
	w.fact("Owed today", "%s %s", account.Amount, account.Currency)
	return nil
}

type paymentAnswer struct {
	EventID string `json:"event_id"`
}

// recordPayment sends one cleared bank payment through the simulated Payments
// sender and waits for the ledger to settle the tax against it.
func (w *walk) recordPayment(ctx context.Context) error {
	var sent paymentAnswer
	err := w.do(ctx, request{
		method: http.MethodPost, path: "/api/v1/simulated-payments/messages", as: asService,
		key: "demo-payment", want: http.StatusCreated,
		body: map[string]any{
			"message": "payment_cleared", "payment_reference": "PAY-DEMO-1",
			"amount": returnNetTax, "currency": w.currency,
			"value_date": filingInstant.Format(dayLayout),
			"channel":    "bank_transfer", "bank_account": "collections",
			"target": map[string]any{"registration_reference": w.vat, "tax_type": taxTypeVAT},
		},
	}, &sent)
	if err != nil {
		return err
	}
	w.fact("Payment", "PAY-DEMO-1 for %s %s sent as event %s", returnNetTax, w.currency, sent.EventID)

	account, err := w.waitForAccount(ctx, "the ledger to settle the payment", func(a accountAnswer) bool {
		return a.NotYetDue == zeroAmount
	})
	if err != nil {
		return err
	}
	if err := expect("amount owed after payment", account.Amount, zeroAmount); err != nil {
		return err
	}
	w.fact("Ledger balance", "%s %s owed, %s still to fall due", account.Amount, account.Currency, account.NotYetDue)
	return nil
}

type closureAnswer struct {
	Reference string `json:"reference"`
}

type statusAnswer struct {
	TIN           string `json:"tin"`
	Status        string `json:"status"`
	EffectiveDate string `json:"effective_date"`
	Request       struct {
		DecisionState string `json:"decision_state"`
		DecidedBy     string `json:"decided_by"`
	} `json:"request"`
}

// verifyPayoutAccount records a bank letter and has a second officer confirm
// it before the taxpayer requests closure of a refund-bearing registration.
func (w *walk) verifyPayoutAccount(ctx context.Context) error {
	const path = "/api/v1/payout-accounts"
	profile := individualProfile()
	var account struct{ Reference, State string }
	if err := w.do(ctx, request{
		method: http.MethodPost, path: path, as: asApplicant, want: http.StatusCreated,
		body: map[string]any{
			"taxpayer_reference": w.taxpayer,
			"account_identifier": "PAYOUT000001",
			"holder_name":        fmt.Sprintf("%s %s", profile["given_names"], profile["family_name"]),
			"step_up_proof":      "123456",
		},
	}, &account); err != nil {
		return err
	}
	letter := map[string]string{"method": "bank_letter", "evidence_sha256": strings.Repeat("a", 64)}
	check := request{
		method: http.MethodPost, path: path + "/" + account.Reference + "/verification",
		as: "payments-maker", body: letter, want: http.StatusOK,
	}
	if err := w.do(ctx, check, nil); err != nil {
		return err
	}
	check.as = "payments-checker"
	letter["decision"] = "verified"
	if err := w.do(ctx, check, &account); err != nil {
		return err
	}
	return expect("payout account state", account.State, "verified")
}

// closeRegistration proposes deregistration as an officer and approves it as an
// independent checker. The registry's clearance gate reads the ledger balance,
// and only a settled account lets the closure through.
func (w *walk) closeRegistration(ctx context.Context) error {
	day := filingInstant.Format(dayLayout)
	if err := w.verifyPayoutAccount(ctx); err != nil {
		return err
	}
	w.fact("Payout account", "two payments officers verified the account for any VAT refund")
	var proposal closureAnswer
	err := w.do(ctx, request{
		method: http.MethodPost, path: pathTaxpayers + w.tin + "/status-requests", as: asMaker, want: http.StatusOK,
		body: map[string]any{
			keyRevision: 1, "proposed_state": statusDeregistered, "reason": "cessation confirmed",
			"supporting_reference": closureEvidence, "event_date": day,
			"verification": map[string]any{
				"source": "documentary_evidence", "evidence_items": []string{"closure_evidence"},
				"evidence_references": []string{closureEvidence}, "event_date": day,
			},
		},
	}, &proposal)
	if err != nil {
		return err
	}
	w.fact("Proposed", "closure %s, by an officer; the registry reads the ledger balance before it clears", proposal.Reference)

	var closed statusAnswer
	err = w.do(ctx, request{
		method: http.MethodPost, path: pathTaxpayers + w.tin + "/status-requests/" + proposal.Reference + approveSuffix,
		as: asChecker, want: http.StatusOK, body: map[string]any{keyRevision: 1, "reason": "clearance passed"},
	}, &closed)
	if err != nil {
		return err
	}
	if err := expect("taxpayer status after closure", closed.Status, statusDeregistered); err != nil {
		return err
	}
	w.fact("Closure", "%s by an independent checker", closed.Request.DecisionState)
	w.fact("Outcome", "taxpayer %s is %s from %s", closed.TIN, closed.Status, closed.EffectiveDate)
	return nil
}

type validityAnswer struct {
	Valid  bool   `json:"valid"`
	Status string `json:"status"`
}

// checkPublicRecord reads the anonymous validity check anyone can make.
func (w *walk) checkPublicRecord(ctx context.Context) error {
	var validity validityAnswer
	err := w.do(ctx, request{
		method: http.MethodGet, path: "/api/v1/public/validity?" + url.Values{"number": {w.tin}}.Encode(),
		want: http.StatusOK,
	}, &validity)
	if err != nil {
		return err
	}
	if err := expect("public status", validity.Status, statusDeregistered); err != nil {
		return err
	}
	w.fact("Public lookup", "TIN %s is %s (valid: %t)", w.tin, validity.Status, validity.Valid)
	return nil
}
