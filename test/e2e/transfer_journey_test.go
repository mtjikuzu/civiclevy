package e2e

import (
	"bytes"
	"net/http"
	"slices"
	"testing"
	"time"
)

const (
	j52TokenSupervisorA = "supervisor-a"
	j52Reason           = "Moved south"
	j52InitialAddress   = "1 Main St, Town, NORTH, 12345, HOME"
	j52DestinationAddr  = "9 South Road, Town, SOUTH, 54321, HOME"
	j52ActionHandedOver = "transfer_handed_over"
	j52ActionAccepted   = "transfer_accepted"
)

// j52TransferCase is the transfer case view returned by the opener, handover
// and acceptance routes.
type j52TransferCase struct {
	Reference          string               `json:"reference"`
	Taxpayer           string               `json:"taxpayer"`
	Party              string               `json:"party"`
	FromOffice         string               `json:"from_office"`
	ToOffice           string               `json:"to_office"`
	TriggerSource      string               `json:"trigger_source"`
	State              string               `json:"state"`
	DistrictVerified   bool                 `json:"district_verified"`
	CompanyVerified    bool                 `json:"company_verified"`
	DestinationCountry string               `json:"destination_country,omitempty"`
	DestinationRegion  string               `json:"destination_region,omitempty"`
	Reason             string               `json:"reason,omitempty"`
	RequestedBy        string               `json:"requested_by,omitempty"`
	ApprovedBy         string               `json:"approved_by,omitempty"`
	ApprovedAt         *time.Time           `json:"approved_at,omitempty"`
	Warnings           []j52TransferWarning `json:"warnings,omitempty"`
	EvidenceReferences []string             `json:"evidence_references,omitempty"`
	Revision           int                  `json:"revision"`
	CreatedAt          time.Time            `json:"created_at"`
	UpdatedAt          time.Time            `json:"updated_at"`
}

type j52TransferWarning struct {
	Source      string `json:"source"`
	TaxType     string `json:"tax_type"`
	BalanceKind string `json:"balance_kind,omitempty"`
	Amount      string `json:"amount,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

type j52AcceptanceTask struct {
	Reference          string               `json:"reference"`
	Transfer           string               `json:"transfer"`
	Taxpayer           string               `json:"taxpayer"`
	Office             string               `json:"office"`
	State              string               `json:"state"`
	Warnings           []j52TransferWarning `json:"warnings,omitempty"`
	EvidenceReferences []string             `json:"evidence_references"`
	CreatedAt          time.Time            `json:"created_at"`
	UpdatedAt          time.Time            `json:"updated_at"`
}

type j52TransferView struct {
	Taxpayer          taxpayerSummary   `json:"taxpayer"`
	HomeOffice        string            `json:"home_office"`
	ReservationHolder string            `json:"reservation_holder,omitempty"`
	Cases             []j52TransferCase `json:"cases"`
}

type j52Address struct {
	Use        string `json:"use"`
	FirstLine  string `json:"first_line"`
	Locality   string `json:"locality"`
	Region     string `json:"region"`
	PostalCode string `json:"postal_code"`
	Country    string `json:"country"`
}

type j52Dossier struct {
	Party    string          `json:"party"`
	Office   string          `json:"office"`
	Revision int             `json:"revision"`
	Taxpayer taxpayerSummary `json:"taxpayer"`
	Profile  struct {
		Evidence *struct {
			Reference string `json:"reference"`
		} `json:"evidence"`
		Addresses []j52Address `json:"addresses"`
	} `json:"profile"`
}

type j52Membership struct {
	Reference      string `json:"reference"`
	Type           string `json:"type"`
	State          string `json:"state"`
	EffectiveStart string `json:"effective_start"`
}

type j52Permission struct {
	Type           string `json:"type"`
	Registration   string `json:"registration"`
	EffectiveState string `json:"effective_state"`
	Allowed        bool   `json:"allowed"`
}

type j52PermissionView struct {
	Taxpayer    string          `json:"taxpayer"`
	TIN         string          `json:"tin"`
	Permissions []j52Permission `json:"permissions"`
}

// j52State is the durable state checked after every named step: the transfer
// case, acceptance task, dossier grant and reservation, the home office and
// active VAT, the effective profile and physical address, queued replacement
// certificates, and what the receiving and former office dossiers answer.
type j52State struct {
	Taxpayer            string
	Case                string
	Tasks               string
	Grants              int64
	Reservations        int64
	HomeOffice          string
	Profile             string
	CertificateRequests int64
	MakerB              int
	CheckerA            int
}

type j52Journey struct {
	t              *testing.T
	a              *app
	fx             approvedTaxpayer
	taxpayerRef    string
	caseRef        string
	handedEvidence []string
}

// TestTransferJourneyThroughProductionRoutes follows J52 end to end on the
// production build: the owner opens a relocation from office A to office B,
// refusals leave the case untouched, office A's supervisor hands it over with
// replay by key, office B's supervisor accepts it and reads the dossier with
// the verified physical address, the former office loses registration,
// membership and permission access, and the replacement certificate prints
// the verified address. The open-case and unposted-return blocker branches
// and the paper archive receipt stay one layer down in the package journey:
// the shipped pack disables physical archive tracking, and the in-memory
// neighbour adapters those branches seed have no HTTP route.
func TestTransferJourneyThroughProductionRoutes(t *testing.T) {
	t.Parallel()
	j := j52Start(t)
	base := j.initialState()
	pending := base
	pending.Case = "pending@1:A>B"
	pending.Reservations = 1
	transferred := pending
	transferred.Case = "transferred@2:A>B"
	transferred.Tasks = "pending:B"
	transferred.Grants = 1
	transferred.MakerB = http.StatusOK
	accepted := transferred
	accepted.Case = "accepted@3:A>B"
	accepted.Tasks = "accepted:B"
	accepted.Reservations = 0
	accepted.HomeOffice = "B"
	accepted.Profile = "2:" + j52DestinationAddr
	accepted.CertificateRequests = 1
	accepted.CheckerA = http.StatusNotFound

	steps := []struct {
		name string
		act  func(t *testing.T)
		want j52State
	}{
		{"a relocation without a reason is refused naming the field", j.refusesRelocationWithoutReason, base},
		{"the owner opens a relocation from office A to office B", j.opensRelocation, pending},
		{"approval without a revision is refused naming the field", j.refusesApprovalWithoutRevision, pending},
		{"the destination supervisor cannot accept a pending case", j.refusesAcceptBeforeHandover, pending},
		{"an independent supervisor in A hands over the case, replayed with the same key", j.handsOver, transferred},
		{"the receiving office sees one acceptance task and the handed-over dossier", j.readsAcceptanceTaskAndDossier, transferred},
		{"only a supervisor reads the acceptance queue or accepts, whatever else the office staff may read", j.refusesQueueBeyondSupervisors, transferred},
		{"the sending supervisor cannot accept the case and GET is not allowed", j.refusesSendingOfficeAccept, transferred},
		{"the destination supervisor accepts the case, replayed with the same key", j.accepts, accepted},
		{"the destination office reads the dossier with the verified address", j.readsMovedDossier, accepted},
		{"the former office loses registration, membership and permission reads", j.formerOfficeLosesAccess, accepted},
		{"the replacement certificate shows the verified address", j.replacementCertificateShowsAddress, accepted},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		got := j.snapshot()
		if got != step.want {
			t.Fatalf("%s durable state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

func j52Start(t *testing.T) *j52Journey {
	t.Helper()
	a := startAppWithEventDelivery(t, newTestDatabase(t, "j52").url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{})
	taxpayerRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN)
	return &j52Journey{t: t, a: a, fx: fx, taxpayerRef: taxpayerRef}
}

func (j *j52Journey) initialState() j52State {
	return j52State{
		Taxpayer:   "active:1",
		HomeOffice: "A",
		Profile:    "1:" + j52InitialAddress,
		MakerB:     http.StatusNotFound,
		CheckerA:   http.StatusOK,
	}
}

func (j *j52Journey) transfersPath() string {
	return "/api/v1/taxpayers/" + j.fx.TIN + "/transfers"
}

func (j *j52Journey) relocationPath() string {
	return j.transfersPath() + "/relocation"
}

func (j *j52Journey) dossierPath() string {
	return "/api/v1/taxpayers/" + j.fx.TIN
}

func j52TransferPath(reference, action string) string {
	return "/api/v1/transfers/" + reference + "/" + action
}

func j52RelocationBody(t *testing.T, reason string) string {
	t.Helper()
	return journeyBody(t, "relocation", map[string]any{
		"address": map[string]any{
			"use": "physical", "first_line": "9 South Road", "locality": "Town",
			"region": "SOUTH", "postal_code": "54321", "country": "HOME",
		},
		"reason": reason,
	})
}

func (j *j52Journey) postWithKey(step, path, token, body, key string) httpResult {
	j.t.Helper()
	resp, err := j.a.do(j.t.Context(), http.MethodPost, path, token, body, key)
	if err != nil {
		j.t.Fatalf("%s: %v", step, err)
	}
	return resp
}

func (j *j52Journey) refusesRelocationWithoutReason(t *testing.T) {
	t.Helper()
	resp := journeyCall(t, j.a, "relocation without reason", http.MethodPost,
		j.relocationPath(), testTokenApplicant1, j52RelocationBody(t, "  "))
	problem := journeyProblemBody(t, "relocation without reason", resp, http.StatusUnprocessableEntity)
	requireJourneyIssue(t, "relocation without reason", problem, "/reason", "missing")
}

func (j *j52Journey) opensRelocation(t *testing.T) {
	t.Helper()
	resp := journeyCall(t, j.a, "open relocation", http.MethodPost,
		j.relocationPath(), testTokenApplicant1, j52RelocationBody(t, j52Reason))
	journeyStatus(t, "open relocation", resp, http.StatusOK)
	var opened j52TransferCase
	journeyDecode(t, "open relocation", resp, &opened)
	j.caseRef = opened.Reference
	requireJourneyTrue(t, "opened reference is present", j.caseRef != "")
	j52AssertOpenedCase(t, j, opened)
	j52AssertPendingReads(t, j)
}

func j52AssertOpenedCase(t *testing.T, j *j52Journey, opened j52TransferCase) {
	t.Helper()
	requireJourneyEqual(t, "opened taxpayer", opened.Taxpayer, j.taxpayerRef)
	requireJourneyEqual(t, "opened party", opened.Party, j.fx.Party)
	requireJourneyEqual(t, "opened route", opened.FromOffice+">"+opened.ToOffice, "A>B")
	requireJourneyEqual(t, "opened trigger", opened.TriggerSource, "relocation")
	requireJourneyEqual(t, "opened state", opened.State, "pending")
	requireJourneyTrue(t, "opened district verified", opened.DistrictVerified)
	requireJourneyEqual(t, "opened company verified", opened.CompanyVerified, false)
	requireJourneyEqual(t, "opened country", opened.DestinationCountry, "HOME")
	requireJourneyEqual(t, "opened region", opened.DestinationRegion, "SOUTH")
	requireJourneyEqual(t, "opened reason", opened.Reason, j52Reason)
	requireJourneyEqual(t, "opened requester", opened.RequestedBy, "principal-applicant-1")
	requireJourneyEqual(t, "opened revision", opened.Revision, 1)
	requireJourneyEqual(t, "opened approver", opened.ApprovedBy, "")
	requireJourneyEqual(t, "opened evidence count", len(opened.EvidenceReferences), 0)
	requireJourneyEqual(t, "opened warnings count", len(opened.Warnings), 0)
	requireJourneyTrue(t, "opened created at", opened.CreatedAt.Equal(testInstant))
	requireJourneyTrue(t, "opened updated at", opened.UpdatedAt.Equal(testInstant))
}

func j52AssertPendingReads(t *testing.T, j *j52Journey) {
	t.Helper()
	view := j52ReadTransferView(t, j.a, testTokenApplicant1, j.transfersPath())
	requireJourneyEqual(t, "view home office", view.HomeOffice, "A")
	requireJourneyEqual(t, "view reservation", view.ReservationHolder, j.caseRef)
	requireJourneyEqual(t, "view case count", len(view.Cases), 1)
	requireJourneyEqual(t, "view case", view.Cases[0].Reference+":"+view.Cases[0].State,
		j.caseRef+":pending")
	requireJourneyEqual(t, "view taxpayer TIN", view.Taxpayer.TIN, j.fx.TIN)

	queueA := j52SupervisorQueue(t, j.a, j52TokenSupervisorA)
	requireJourneyEqual(t, "office A queue", len(queueA), 1)
	requireJourneyEqual(t, "queued case", queueA[0].Reference+":"+queueA[0].ToOffice+":"+queueA[0].State,
		j.caseRef+":B:pending")
	requireJourneyTrue(t, "queued destination verified", queueA[0].DistrictVerified)
	requireJourneyEqual(t, "office B queue", len(j52SupervisorQueue(t, j.a, testTokenSupervisorB)), 0)
}

func j52ReadTransferView(t *testing.T, a *app, token, path string) j52TransferView {
	t.Helper()
	resp := journeyCall(t, a, "read transfer view", http.MethodGet, path, token, "")
	journeyStatus(t, "read transfer view", resp, http.StatusOK)
	var view j52TransferView
	journeyDecode(t, "read transfer view", resp, &view)
	return view
}

func j52SupervisorQueue(t *testing.T, a *app, token string) []j52TransferCase {
	t.Helper()
	resp := journeyCall(t, a, "read supervisor queue", http.MethodGet,
		"/api/v1/transfers/supervisor-queue", token, "")
	journeyStatus(t, "read supervisor queue", resp, http.StatusOK)
	var queue []j52TransferCase
	journeyDecode(t, "read supervisor queue", resp, &queue)
	return queue
}

func (j *j52Journey) refusesApprovalWithoutRevision(t *testing.T) {
	t.Helper()
	resp := journeyCall(t, j.a, "approve without revision", http.MethodPost,
		j52TransferPath(j.caseRef, "approve"), j52TokenSupervisorA, `{}`)
	problem := journeyProblemBody(t, "approve without revision", resp, http.StatusUnprocessableEntity)
	requireJourneyIssue(t, "approve without revision", problem, "/revision", "missing")
}

func (j *j52Journey) refusesAcceptBeforeHandover(t *testing.T) {
	t.Helper()
	resp := journeyCall(t, j.a, "accept pending case", http.MethodPost,
		j52TransferPath(j.caseRef, "accept"), testTokenSupervisorB, "")
	journeyConflict(t, "accept pending case", resp, "/transfer", "transfer_state_refused")
}

func (j *j52Journey) handsOver(t *testing.T) {
	t.Helper()
	// Accounting posts a return with tax due, so the ledger answers a debit the
	// handover carries as a warning. Without a posting the answer would depend
	// on when delivery opened the account.
	a1sApplyHandoff(t, j.a, ledgerRegistration(t, j.a, j.fx.VAT.Reference).firstPosting("J52", 120000, ""))
	body := journeyBody(t, "hand over", map[string]any{"revision": 1})
	path := j52TransferPath(j.caseRef, "approve")
	first := j.postWithKey("hand over", path,
		j52TokenSupervisorA, body, "j52-handover")
	journeyStatus(t, "hand over", first, http.StatusOK)
	var handed j52TransferCase
	journeyDecode(t, "hand over", first, &handed)
	j.handedEvidence = append([]string(nil), handed.EvidenceReferences...)
	j52AssertHandedOver(t, j, handed)
	replay := j.postWithKey("hand over replay", path,
		j52TokenSupervisorA, body, "j52-handover")
	journeyStatus(t, "hand over replay", replay, http.StatusOK)
	requireJourneyEqual(t, "hand over replay body", string(replay.Body), string(first.Body))
}

func j52AssertHandedOver(t *testing.T, j *j52Journey, handed j52TransferCase) {
	t.Helper()
	requireJourneyEqual(t, "handed reference", handed.Reference, j.caseRef)
	requireJourneyEqual(t, "handed state", handed.State, "transferred")
	requireJourneyEqual(t, "handed revision", handed.Revision, 2)
	requireJourneyEqual(t, "handed approver", handed.ApprovedBy, "principal-supervisor-a")
	requireJourneyTrue(t, "handed approved at", handed.ApprovedAt != nil && handed.ApprovedAt.Equal(testInstant))
	requireJourneyTrue(t, "handed updated at", handed.UpdatedAt.Equal(testInstant))
	requireJourneyTrue(t, "handed evidence names the registration proof",
		slices.Contains(handed.EvidenceReferences, "PROOF12345"))
	requireJourneyEqual(t, "handed warning count", len(handed.Warnings), 1)
	requireJourneyEqual(t, "handed warning source",
		handed.Warnings[0].Source+":"+handed.Warnings[0].TaxType, "balance:vat")
	requireJourneyEqual(t, "handed balance warning",
		handed.Warnings[0].BalanceKind+":"+handed.Warnings[0].Amount, a1sKindDebit+":"+a1sDebitAmount)
	requireJourneyTrue(t, "handed balance warning is available", !handed.Warnings[0].Unavailable)
	requireJourneyEqual(t, "handover history count", readJSONCount(t, j.a.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		j.caseRef, j52ActionHandedOver), int64(1))
}

func (j *j52Journey) readsAcceptanceTaskAndDossier(t *testing.T) {
	t.Helper()
	tasksB := j52AcceptanceTasks(t, j.a, testTokenSupervisorB)
	requireJourneyEqual(t, "office B acceptance tasks", len(tasksB), 1)
	task := tasksB[0]
	requireJourneyEqual(t, "task reference", task.Reference, "acceptance-"+j.caseRef)
	requireJourneyEqual(t, "task transfer", task.Transfer, j.caseRef)
	requireJourneyEqual(t, "task taxpayer", task.Taxpayer, j.taxpayerRef)
	requireJourneyEqual(t, "task office", task.Office, "B")
	requireJourneyEqual(t, "task state", task.State, "pending")
	requireJourneyTrue(t, "task created at", task.CreatedAt.Equal(testInstant))
	requireJourneyTrue(t, "task updated at", task.UpdatedAt.Equal(testInstant))
	requireJourneyEqual(t, "task warning count", len(task.Warnings), 1)
	requireJourneyEqual(t, "task warning source",
		task.Warnings[0].Source+":"+task.Warnings[0].TaxType, "balance:vat")
	requireJourneyEqual(t, "task balance warning",
		task.Warnings[0].BalanceKind+":"+task.Warnings[0].Amount, a1sKindDebit+":"+a1sDebitAmount)
	requireJourneyTrue(t, "task balance warning is available", !task.Warnings[0].Unavailable)
	requireJourneyTrue(t, "task carries the handed-over evidence",
		slices.Equal(task.EvidenceReferences, j.handedEvidence))
	requireJourneyEqual(t, "office A acceptance tasks", len(j52AcceptanceTasks(t, j.a, j52TokenSupervisorA)), 0)
	dossier := j52ReadDossier(t, j.a, testTokenMakerB, j.dossierPath())
	requireJourneyEqual(t, "handed-over dossier party", dossier.Party, j.fx.Party)
	requireJourneyEqual(t, "handed-over dossier office", dossier.Office, "A")
	requireJourneyEqual(t, "handed-over dossier revision", dossier.Revision, 1)
	requireJourneyEqual(t, "handed-over dossier TIN", dossier.Taxpayer.TIN, j.fx.TIN)
	requireJourneyTrue(t, "handed-over dossier evidence",
		dossier.Profile.Evidence != nil && dossier.Profile.Evidence.Reference == "PROOF12345")
	requireJourneyEqual(t, "handed-over dossier address", j52PhysicalAddress(t, dossier), j52ExpectedInitialAddress())
}

func j52AcceptanceTasks(t *testing.T, a *app, token string) []j52AcceptanceTask {
	t.Helper()
	resp := journeyCall(t, a, "read acceptance tasks", http.MethodGet,
		"/api/v1/transfers/acceptance-tasks", token, "")
	journeyStatus(t, "read acceptance tasks", resp, http.StatusOK)
	var tasks []j52AcceptanceTask
	journeyDecode(t, "read acceptance tasks", resp, &tasks)
	return tasks
}

func j52ReadDossier(t *testing.T, a *app, token, path string) j52Dossier {
	t.Helper()
	resp := journeyCall(t, a, "read dossier", http.MethodGet, path, token, "")
	journeyStatus(t, "read dossier", resp, http.StatusOK)
	var dossier j52Dossier
	journeyDecode(t, "read dossier", resp, &dossier)
	return dossier
}

func j52ExpectedInitialAddress() j52Address {
	return j52Address{
		Use: "physical", FirstLine: "1 Main St", Locality: "Town",
		Region: "NORTH", PostalCode: "12345", Country: "HOME",
	}
}

func j52ExpectedDestinationAddress() j52Address {
	return j52Address{
		Use: "physical", FirstLine: "9 South Road", Locality: "Town",
		Region: "SOUTH", PostalCode: "54321", Country: "HOME",
	}
}

func j52PhysicalAddress(t *testing.T, dossier j52Dossier) j52Address {
	t.Helper()
	for _, address := range dossier.Profile.Addresses {
		if address.Use == "physical" {
			return address
		}
	}
	t.Fatalf("dossier has no physical address: %+v", dossier.Profile.Addresses)
	return j52Address{}
}

// refusesQueueBeyondSupervisors reads the destination acceptance queue as every
// non-supervisor role the office has. The destination maker and checker may
// read the handed-over dossier, but the queue and the acceptance are the
// supervisor's alone.
func (j *j52Journey) refusesQueueBeyondSupervisors(t *testing.T) {
	t.Helper()
	for _, token := range []string{testTokenApplicant1, testTokenMakerB, testTokenCheckerB, testTokenAuditorA, testTokenMakerA, testTokenCheckerA} {
		step := token + " reads the acceptance queue"
		resp := journeyCall(t, j.a, step, http.MethodGet, "/api/v1/transfers/acceptance-tasks", token, "")
		journeyProblem(t, step, resp, http.StatusForbidden)
	}
	for _, token := range []string{testTokenMakerB, testTokenCheckerB} {
		step := token + " accepts the transfer"
		resp := journeyCall(t, j.a, step, http.MethodPost, j52TransferPath(j.caseRef, "accept"), token, "")
		journeyProblem(t, step, resp, http.StatusForbidden)
	}
	requireJourneyEqual(t, "supervisor B still sees the task", len(j52AcceptanceTasks(t, j.a, testTokenSupervisorB)), 1)
}

func (j *j52Journey) refusesSendingOfficeAccept(t *testing.T) {
	t.Helper()
	acceptPath := j52TransferPath(j.caseRef, "accept")
	resp := journeyCall(t, j.a, "sending supervisor accepts", http.MethodPost,
		acceptPath, j52TokenSupervisorA, "")
	journeyProblem(t, "sending supervisor accepts", resp, http.StatusNotFound)
	get := journeyCall(t, j.a, "GET accept", http.MethodGet, acceptPath, testTokenSupervisorB, "")
	journeyProblem(t, "GET accept", get, http.StatusMethodNotAllowed)
	requireJourneyEqual(t, "accept Allow header", get.Header.Get("Allow"), http.MethodPost)
}

func (j *j52Journey) accepts(t *testing.T) {
	t.Helper()
	moved := testInstant.Add(time.Hour)
	j.a.clock.Set(moved)
	path := j52TransferPath(j.caseRef, "accept")
	first := j.postWithKey("accept transfer", path,
		testTokenSupervisorB, "", "j52-accept")
	journeyStatus(t, "accept transfer", first, http.StatusOK)
	var accepted j52TransferCase
	journeyDecode(t, "accept transfer", first, &accepted)
	j52AssertAccepted(t, j, accepted, moved)
	replay := j.postWithKey("accept replay", path,
		testTokenSupervisorB, "", "j52-accept")
	journeyStatus(t, "accept replay", replay, http.StatusOK)
	requireJourneyEqual(t, "accept replay body", string(replay.Body), string(first.Body))
}

func j52AssertAccepted(t *testing.T, j *j52Journey, accepted j52TransferCase, moved time.Time) {
	t.Helper()
	requireJourneyEqual(t, "accepted reference", accepted.Reference, j.caseRef)
	requireJourneyEqual(t, "accepted state", accepted.State, "accepted")
	requireJourneyEqual(t, "accepted revision", accepted.Revision, 3)
	requireJourneyEqual(t, "accepted approver", accepted.ApprovedBy, "principal-supervisor-a")
	requireJourneyTrue(t, "accepted updated at", accepted.UpdatedAt.Equal(moved))
	requireJourneyTrue(t, "accepted keeps the handed-over evidence",
		slices.Equal(accepted.EvidenceReferences, j.handedEvidence))
	requireJourneyEqual(t, "accepted history count", readJSONCount(t, j.a.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		j.caseRef, j52ActionAccepted), int64(1))
	requireJourneyEqual(t, "accepted history", readJSONString(t, j.a.store,
		`SELECT actor || '|' || office || '|' || (metadata->>'accepted_by') || '|' || (metadata->>'from_office') || '|' || (metadata->>'to_office')
		 FROM history_record WHERE target = $1 AND action = $2`,
		j.caseRef, j52ActionAccepted), "principal-supervisor-b|B|principal-supervisor-b|A|B")
}

func (j *j52Journey) readsMovedDossier(t *testing.T) {
	t.Helper()
	dossier := j52ReadDossier(t, j.a, testTokenCheckerB, j.dossierPath())
	requireJourneyEqual(t, "moved dossier party", dossier.Party, j.fx.Party)
	requireJourneyEqual(t, "moved dossier office", dossier.Office, "B")
	requireJourneyEqual(t, "moved dossier revision", dossier.Revision, 2)
	requireJourneyEqual(t, "moved dossier TIN", dossier.Taxpayer.TIN, j.fx.TIN)
	requireJourneyEqual(t, "moved dossier address",
		j52PhysicalAddress(t, dossier), j52ExpectedDestinationAddress())
}

func (j *j52Journey) formerOfficeLosesAccess(t *testing.T) {
	t.Helper()
	cutoff := j.a.clock.Now().UTC().Format(time.RFC3339)
	detail := journeyCall(t, j.a, "former office registration read", http.MethodGet,
		"/api/v1/registrations/"+j.fx.Reference, testTokenCheckerA, "")
	journeyProblem(t, "former office registration read", detail, http.StatusNotFound)
	denied := journeyCall(t, j.a, "former office memberships", http.MethodGet,
		j.dossierPath()+"/memberships?recorded_at="+cutoff, testTokenCheckerA, "")
	journeyProblem(t, "former office memberships", denied, http.StatusNotFound)
	permissions := journeyCall(t, j.a, "former office permissions", http.MethodGet,
		j.dossierPath()+"/effective-permissions?recorded_at="+cutoff, testTokenCheckerA, "")
	journeyProblem(t, "former office permissions", permissions, http.StatusNotFound)
	requireJourneyEqual(t, "former office refusal rows", readJSONCount(t, j.a.store,
		`SELECT count(*) FROM history_record
		 WHERE actor = 'principal-checker-a' AND action = 'refusal' AND outcome = 'denied'
		   AND reason = 'not_found' AND target IN ('type-registration', 'effective-permissions')`), int64(2))

	j52AssertReceivingOfficeReads(t, j, cutoff)
}

func j52AssertReceivingOfficeReads(t *testing.T, j *j52Journey, cutoff string) {
	t.Helper()
	memberships := journeyCall(t, j.a, "receiving office memberships", http.MethodGet,
		j.dossierPath()+"/memberships?recorded_at="+cutoff, testTokenCheckerB, "")
	journeyStatus(t, "receiving office memberships", memberships, http.StatusOK)
	var members []j52Membership
	journeyDecode(t, "receiving office memberships", memberships, &members)
	requireJourneyEqual(t, "receiving office membership count", len(members), 1)
	requireJourneyEqual(t, "receiving office membership",
		members[0].Reference+":"+members[0].Type+":"+members[0].State, j.fx.VAT.Reference+":vat:active")
	requireJourneyEqual(t, "receiving office membership start", members[0].EffectiveStart,
		testInstant.Format(time.DateOnly))

	permissions := journeyCall(t, j.a, "receiving office permissions", http.MethodGet,
		j.dossierPath()+"/effective-permissions?recorded_at="+cutoff, testTokenCheckerB, "")
	journeyStatus(t, "receiving office permissions", permissions, http.StatusOK)
	var view j52PermissionView
	journeyDecode(t, "receiving office permissions", permissions, &view)
	requireJourneyEqual(t, "receiving office permission TIN", view.TIN, j.fx.TIN)
	requireJourneyEqual(t, "receiving office permission count", len(view.Permissions), 1)
	permission := view.Permissions[0]
	requireJourneyEqual(t, "receiving office permission type", permission.Type, "vat")
	requireJourneyEqual(t, "receiving office permission registration", permission.Registration, j.fx.VAT.Reference)
	requireJourneyEqual(t, "receiving office permission state", permission.EffectiveState, "active")
	requireJourneyTrue(t, "receiving office permission allowed", permission.Allowed)
}

func (j *j52Journey) replacementCertificateShowsAddress(t *testing.T) {
	t.Helper()
	j52WaitFor(t, "replacement registration certificate", func() (bool, error) {
		var valid, invalid int64
		err := j.a.store.QueryRow(t.Context(),
			`SELECT
			   (SELECT count(*) FROM issued_credential WHERE taxpayer = $1 AND kind = 'registration' AND status = 'valid'),
			   (SELECT count(*) FROM issued_credential WHERE taxpayer = $1 AND kind = 'registration' AND status = 'invalid')`,
			j.taxpayerRef).Scan(&valid, &invalid)
		return valid == 1 && invalid == 1, err
	})
	resp := journeyCall(t, j.a, "replacement certificate download", http.MethodGet,
		"/api/v1/profile/certificate", testTokenApplicant1, "")
	journeyStatus(t, "replacement certificate download", resp, http.StatusOK)
	requireJourneyTrue(t, "certificate content type",
		resp.Header.Get("Content-Type") == "application/pdf")
	requireJourneyTrue(t, "certificate cache policy",
		resp.Header.Get("Cache-Control") == "no-store")
	requireJourneyTrue(t, "replacement certificate prints the verified address",
		bytes.Contains(resp.Body, []byte(j52DestinationAddr)))
}

func (j *j52Journey) snapshot() j52State {
	t := j.t
	t.Helper()
	return j52State{
		Taxpayer: readJSONString(t, j.a.store,
			`SELECT status || ':' || revision FROM taxpayer WHERE reference = $1`, j.taxpayerRef),
		Case: readJSONString(t, j.a.store,
			`SELECT COALESCE(string_agg(state || '@' || revision || ':' || from_office || '>' || to_office, ',' ORDER BY created_at, reference), '')
			 FROM transfer_case WHERE taxpayer = $1`, j.taxpayerRef),
		Tasks: readJSONString(t, j.a.store,
			`SELECT COALESCE(string_agg(state || ':' || office, ',' ORDER BY created_at, reference), '')
			 FROM transfer_acceptance_task WHERE taxpayer = $1`, j.taxpayerRef),
		Grants: readJSONCount(t, j.a.store,
			`SELECT count(*) FROM transfer_dossier_grant WHERE taxpayer = $1`, j.taxpayerRef),
		Reservations: readJSONCount(t, j.a.store,
			`SELECT count(*) FROM registration_reservation WHERE taxpayer = $1`, j.taxpayerRef),
		HomeOffice: readJSONString(t, j.a.store,
			`SELECT office FROM party WHERE reference = $1`, j.fx.Party),
		Profile: j52ProfileSnapshot(t, j.a, j.fx.Party),
		CertificateRequests: readJSONCount(t, j.a.store,
			`SELECT count(*) FROM outbound_request WHERE taxpayer = $1 AND kind = 'certificate_replacement'`, j.taxpayerRef),
		MakerB:   j52DossierStatus(t, j.a, testTokenMakerB, j.dossierPath()),
		CheckerA: j52DossierStatus(t, j.a, testTokenCheckerA, j.dossierPath()),
	}
}

func j52ProfileSnapshot(t *testing.T, a *app, partyRef string) string {
	t.Helper()
	return readJSONString(t, a.store,
		`SELECT v.revision || ':' || COALESCE((
		   SELECT concat_ws(', ', address->>'first_line', address->>'second_line',
		     address->>'locality', address->>'region', address->>'postal_code',
		     address->>'district_code', address->>'country')
		   FROM jsonb_array_elements(v.profile->'addresses') address
		   WHERE address->>'use' = 'physical'
		   LIMIT 1), '')
		 FROM party p
		 JOIN party_profile_version v ON v.party = p.reference AND v.revision = p.revision
		 WHERE p.reference = $1`, partyRef)
}

func j52DossierStatus(t *testing.T, a *app, token, path string) int {
	t.Helper()
	resp := journeyCall(t, a, "dossier access", http.MethodGet, path, token, "")
	return resp.Status
}

func j52WaitFor(t *testing.T, what string, check func() (bool, error)) {
	t.Helper()
	for range 500 {
		ok, err := check()
		if err != nil {
			t.Fatalf("wait for %s: %v", what, err)
		}
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
