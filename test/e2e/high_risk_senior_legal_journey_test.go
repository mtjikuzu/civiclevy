package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"
)

const (
	j12ProofReference        = "PROOF12345"
	j12BankReference         = "BANKREF12345"
	j12BankConfirmationProof = "BANKCONFIRM01"
	j12SiteVisitProof        = "SITEVISIT"
	j12FirstProofContent     = "%PDF-1.7\nlegal first\n%%EOF"
	j12SecondProofContent    = "%PDF-1.7\nlegal second\n%%EOF"
	j12BankLetterContent     = "%PDF-1.7\nbank letter\n%%EOF"
	j12VisitProofContent     = "%PDF-1.7\nsite visit\n%%EOF"
)

type j12Clock struct {
	Application   string   `json:"application"`
	State         string   `json:"state"`
	ActiveSeconds int64    `json:"active_seconds"`
	OnHoldSeconds int64    `json:"on_hold_seconds"`
	ActiveHours   float64  `json:"active_hours"`
	OnHoldHours   float64  `json:"on_hold_hours"`
	HoldReasons   []string `json:"hold_reasons"`
}

type j12Referral struct {
	Reference           string            `json:"reference"`
	Application         string            `json:"application"`
	ApplicationRevision int               `json:"application_revision"`
	Question            string            `json:"question"`
	State               string            `json:"state"`
	ReferredBy          string            `json:"referred_by"`
	Office              string            `json:"office"`
	AnsweredBy          string            `json:"answered_by"`
	Opinion             string            `json:"opinion"`
	EvidenceReferences  []string          `json:"evidence_references"`
	AttachmentDigests   map[string]string `json:"attachment_digests"`
	AnsweredAt          *time.Time        `json:"answered_at"`
	ProcessingClock     *j12Clock         `json:"processing_clock"`
	ApplicationState    string            `json:"application_state"`
	Holds               []string          `json:"holds"`
}

type j12History struct {
	Action         string         `json:"action"`
	Actor          string         `json:"actor"`
	Reason         string         `json:"reason"`
	Metadata       map[string]any `json:"metadata"`
	TargetRevision int            `json:"target_revision"`
}

type j12SharedBank struct {
	Shared                   bool `json:"shared"`
	Cleared                  bool `json:"cleared"`
	RequiresBankConfirmation bool `json:"requires_bank_confirmation"`
}

type j12Risk struct {
	Application         string            `json:"application"`
	ApplicationRevision int               `json:"application_revision"`
	Revision            int               `json:"revision"`
	Stage               string            `json:"stage"`
	AssessedAt          string            `json:"assessed_at"`
	PackVersion         string            `json:"pack_version"`
	RuleID              string            `json:"rule_id"`
	Band                string            `json:"band"`
	Tier                string            `json:"tier"`
	Total               int               `json:"total"`
	Reasons             []string          `json:"reasons"`
	Contributions       []j12Contribution `json:"contributions"`
}

type j12Contribution struct {
	Factor string `json:"factor"`
	Value  int    `json:"value"`
	Weight int    `json:"weight"`
}

type j12RiskDelivery struct {
	EventReference      string   `json:"event_reference"`
	Application         string   `json:"application"`
	ApplicationRevision int      `json:"application_revision"`
	TraderID            string   `json:"trader_id"`
	Reasons             []string `json:"review_reasons"`
	State               string   `json:"state"`
	Attempts            int      `json:"attempts"`
	ReceiptReference    string   `json:"receipt_reference"`
}

type j12Application struct {
	Reference       string             `json:"reference"`
	State           string             `json:"state"`
	Revision        int                `json:"revision"`
	Office          string             `json:"office"`
	Owner           string             `json:"owner"`
	Maker           string             `json:"maker"`
	Holds           []string           `json:"holds"`
	Party           string             `json:"party"`
	TaxpayerRef     string             `json:"taxpayer_reference"`
	Taxpayer        *taxpayerSummary   `json:"taxpayer"`
	ProcessingClock *j12Clock          `json:"processing_clock"`
	LegalReferrals  []j12Referral      `json:"legal_referrals"`
	History         []j12History       `json:"history"`
	Candidates      []journeyCandidate `json:"candidates"`
	SharedBank      *j12SharedBank     `json:"shared_bank"`
	RiskPreview     *j12Risk           `json:"risk_preview"`
	Risk            *j12Risk           `json:"risk"`
	RiskDelivery    *j12RiskDelivery   `json:"risk_delivery"`
}

type j12Dossier struct {
	Application    string          `json:"application"`
	Revision       int             `json:"revision"`
	Taxpayer       taxpayerSummary `json:"taxpayer"`
	LegalReferrals []j12Referral   `json:"legal_referrals"`
}

type j12ApprovalPolicy struct {
	Tier         string   `json:"tier"`
	Requirements []string `json:"requirements"`
	Barred       bool     `json:"barred"`
}

func j12Digest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func j12SortedJoin(values []string) string {
	sorted := append([]string(nil), values...)
	sort.Strings(sorted)
	return strings.Join(sorted, ",")
}

type j12EvidenceUpload struct {
	application string
	reference   string
	revision    int
	content     string
}

func j12UploadEvidence(t *testing.T, step string, a *app, token string, upload j12EvidenceUpload) taxAttachmentView {
	t.Helper()
	body := journeyBody(t, step, map[string]any{
		"revision": upload.revision, "reference": upload.reference, "media_type": "application/pdf", "content": []byte(upload.content),
	})
	resp := journeyCall(t, a, step, http.MethodPost, "/api/v1/parties/drafts/"+upload.application+"/evidence", token, body)
	return taxDecode[taxAttachmentView](t, step, resp, http.StatusCreated)
}

type j12EvidenceVerify struct {
	application string
	reference   string
	revision    int
	version     int
}

func j12VerifyEvidence(t *testing.T, step string, a *app, token string, verify j12EvidenceVerify) taxAttachmentView {
	t.Helper()
	body := journeyBody(t, step, map[string]any{"revision": verify.revision, "version": verify.version, "action": "verify"})
	resp := journeyCall(t, a, step, http.MethodPost,
		"/api/v1/parties/drafts/"+verify.application+"/evidence/"+verify.reference, token, body)
	return taxDecode[taxAttachmentView](t, step, resp, http.StatusOK)
}

func j12FieldProblem(t *testing.T, step string, resp httpResult, status int, pointer, reason string) {
	t.Helper()
	problem := journeyProblemBody(t, step, resp, status)
	issue := requireJourneyIssue(t, step, problem, pointer, reason)
	requireJourneyTrue(t, step+": issue has no detail", issue.Detail != "")
}

func j12RequireContains(t *testing.T, step, body string, values ...string) {
	t.Helper()
	for _, value := range values {
		if !strings.Contains(body, value) {
			t.Fatalf("%s: response missing %q: %s", step, value, body)
		}
	}
}

func j12RequireHistory(t *testing.T, step string, history []j12History, action, actor string) j12History {
	t.Helper()
	for _, entry := range history {
		if entry.Action == action && entry.Actor == actor {
			return entry
		}
	}
	t.Fatalf("%s: history missing %s by %s in %+v", step, action, actor, history)
	return j12History{}
}

func j12ContributionFact(t *testing.T, step string, contributions []j12Contribution, factor string) j12Contribution {
	t.Helper()
	for _, contribution := range contributions {
		if contribution.Factor == factor {
			return contribution
		}
	}
	t.Fatalf("%s: contribution %q missing from %+v", step, factor, contributions)
	return j12Contribution{}
}

func j12RequireContribution(t *testing.T, step string, contributions []j12Contribution, factor string, value, weight int) {
	t.Helper()
	got := j12ContributionFact(t, step, contributions, factor)
	requireJourneyEqual(t, step+" "+factor+" value", got.Value, value)
	requireJourneyEqual(t, step+" "+factor+" weight", got.Weight, weight)
}

func j12ProblemDetail(t *testing.T, step string, resp httpResult, status int) {
	t.Helper()
	problem := journeyProblemBody(t, step, resp, status)
	requireJourneyTrue(t, step+": problem detail missing", strings.TrimSpace(problem.Detail) != "")
}

// --- J20: legal referral, opinion, decision --------------------------------

type j20State struct {
	Application string
	Clock       string
	Referrals   string
	Evidence    string
	History     string
	Notices     string
	Records     string
}

type j20Fixture struct {
	t            *testing.T
	a            *app
	applicant    string
	reference    string
	question     string
	opinion      string
	returnReason string
	referralRef  string
	digest1      string
	digest2      string
}

func (f *j20Fixture) snapshot(t *testing.T) j20State {
	t.Helper()
	return j20State{
		Application: readJSONString(t, f.a.store,
			`SELECT office||':'||state||'@'||revision||':['||COALESCE((SELECT string_agg(h,',' ORDER BY h) FROM unnest(holds) h),'')||']'
			 FROM party_application WHERE reference=$1`, f.reference),
		Clock: readJSONString(t, f.a.store,
			`SELECT COALESCE((SELECT state||':'||COALESCE((SELECT string_agg(r,',' ORDER BY r) FROM unnest(hold_reasons) r),'')||':'||active_seconds||':'||on_hold_seconds
			 FROM application_processing_clock WHERE application=$1),'')`, f.reference),
		Referrals: readJSONString(t, f.a.store,
			`SELECT COALESCE((SELECT string_agg(state||'@'||application_revision||':'||referred_by||'>'||COALESCE(answered_by,'')||':'||COALESCE(attachment_digests->>'PROOF12345','')||':'||COALESCE(array_to_string(evidence_references,','),'')||':'||COALESCE(opinion,''), ',' ORDER BY reference)
			 FROM legal_referral WHERE application=$1),'')`, f.reference),
		Evidence: readJSONString(t, f.a.store,
			`SELECT COALESCE((SELECT string_agg(reference||'='||review_state||':'||scan||'@'||revision||':'||digest, ',' ORDER BY revision,reference)
			 FROM application_evidence WHERE application=$1),'')`, f.reference),
		History: readJSONString(t, f.a.store,
			`SELECT COALESCE((SELECT string_agg(action||'='||actor||'@'||target_revision, ',' ORDER BY id)
			 FROM history_record WHERE target=$1 AND action IN ('application_submitted','application_held','legal_referral_opened','application_returned','application_revision_started','legal_opinion_recorded','application_approved','registration_completed')),'')`, f.reference),
		Notices: readJSONString(t, f.a.store,
			`SELECT COALESCE((SELECT string_agg(data->>'action'||'='||COALESCE(data->>'recipient',''), ',' ORDER BY data->>'action')
			 FROM domain_events_outbox WHERE data->>'action' IN ('legal_advice_referred','legal_advice_returned')),'')`),
		Records: readJSONString(t, f.a.store,
			`SELECT (SELECT count(*) FROM taxpayer)::text||':'||COALESCE((SELECT t.status FROM taxpayer t JOIN party_application a ON a.party_ref=t.party WHERE a.reference=$1),'')`, f.reference),
	}
}

func (f *j20Fixture) submitRevisionOne(t *testing.T) {
	t.Helper()
	draft := journeyCreateDraft(t, f.a, f.applicant, "individual", validIndividualProfile())
	f.reference = draft.Reference
	attachment := j12UploadEvidence(t, "upload first proof", f.a, f.applicant,
		j12EvidenceUpload{f.reference, j12ProofReference, 1, j12FirstProofContent})
	requireJourneyEqual(t, "first proof review state", attachment.ReviewState, "attached")
	requireJourneyEqual(t, "first proof clean", attachment.Verified, true)
	requireJourneyEqual(t, "first proof digest", attachment.SHA256, f.digest1)
	resp := journeyRequest(t, f.a, f.applicant, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/submit", map[string]any{"revision": 1})
	app := taxDecode[j12Application](t, "submit revision 1", resp, http.StatusOK)
	requireJourneyEqual(t, "submitted state", app.State, "submitted")
	requireJourneyEqual(t, "submitted revision", app.Revision, 1)
	requireJourneyEqual(t, "submitted holds", j12SortedJoin(app.Holds), "")
	requireJourneyTrue(t, "no taxpayer before approval", app.Taxpayer == nil && app.Party == "")
	requireJourneyTrue(t, "processing clock active", app.ProcessingClock != nil &&
		app.ProcessingClock.State == "active" && app.ProcessingClock.ActiveSeconds == 0 &&
		len(app.ProcessingClock.HoldReasons) == 0)
}

func (f *j20Fixture) refuseReferralAndOpen(t *testing.T) {
	t.Helper()
	f.a.clock.Set(testInstant.Add(time.Hour))
	path := "/api/v1/registrations/" + f.reference + "/legal-referrals"
	resp := journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost, path,
		map[string]any{"revision": 1, "question": f.question})
	j12ProblemDetail(t, "checker refers application", resp, http.StatusForbidden)
	resp = journeyRequest(t, f.a, testTokenSupervisorB, http.MethodPost, path,
		map[string]any{"revision": 1, "question": f.question})
	j12ProblemDetail(t, "wrong office refers application", resp, http.StatusNotFound)
	resp = journeyRequest(t, f.a, "supervisor-a", http.MethodPost, path, map[string]any{"revision": 1})
	j12FieldProblem(t, "referral missing question", resp, http.StatusUnprocessableEntity, "/question", "missing")
	resp = journeyRequest(t, f.a, "supervisor-a", http.MethodPost, path,
		map[string]any{"revision": 1, "question": "   "})
	j12FieldProblem(t, "referral blank question", resp, http.StatusUnprocessableEntity, "/question", "blank")
	resp = journeyRequest(t, f.a, "supervisor-a", http.MethodPost, path,
		map[string]any{"revision": 1, "question": strings.Repeat("q", 1001)})
	j12FieldProblem(t, "referral overlong question", resp, http.StatusUnprocessableEntity, "/question", "too_long")
	resp = journeyRequest(t, f.a, "supervisor-a", http.MethodPost, path,
		map[string]any{"revision": 2, "question": f.question})
	j12FieldProblem(t, "referral stale revision", resp, http.StatusConflict, "/revision", "stale_revision")

	resp = journeyRequest(t, f.a, "supervisor-a", http.MethodPost, path,
		map[string]any{"revision": 1, "question": f.question})
	app := taxDecode[j12Application](t, "refer application", resp, http.StatusOK)
	requireJourneyEqual(t, "referred state", app.State, "held")
	requireJourneyEqual(t, "referred holds", j12SortedJoin(app.Holds), "legal_advice")
	requireJourneyEqual(t, "referral count", len(app.LegalReferrals), 1)
	referral := app.LegalReferrals[0]
	f.referralRef = referral.Reference
	requireJourneyTrue(t, "referral reference", f.referralRef != "")
	requireJourneyEqual(t, "referral state", referral.State, "open")
	requireJourneyEqual(t, "referral revision", referral.ApplicationRevision, 1)
	requireJourneyEqual(t, "referral question", referral.Question, f.question)
	requireJourneyEqual(t, "referral author", referral.ReferredBy, "principal-supervisor-a")
	requireJourneyEqual(t, "referral office", referral.Office, "A")
	requireJourneyEqual(t, "referral application state", referral.ApplicationState, "held")
	requireJourneyTrue(t, "referral clock paused", referral.ProcessingClock != nil &&
		referral.ProcessingClock.State == "paused" && referral.ProcessingClock.ActiveSeconds == 3600 &&
		referral.ProcessingClock.OnHoldSeconds == 0 &&
		j12SortedJoin(referral.ProcessingClock.HoldReasons) == "legal_advice")
	requireJourneyTrue(t, "application clock paused", app.ProcessingClock != nil &&
		app.ProcessingClock.State == "paused" && app.ProcessingClock.ActiveSeconds == 3600 &&
		j12SortedJoin(app.ProcessingClock.HoldReasons) == "legal_advice")

	resp = journeyRequest(t, f.a, "supervisor-a", http.MethodPost, path,
		map[string]any{"revision": 1, "question": "a second question"})
	j12FieldProblem(t, "second open referral", resp, http.StatusConflict, "/legal_referral", "legal_referral_conflict")
	resp = journeyRequest(t, f.a, "supervisor-a", http.MethodGet, "/api/v1/legal-referrals/review-queue", nil)
	j12ProblemDetail(t, "supervisor reads legal queue", resp, http.StatusForbidden)
	resp = journeyRequest(t, f.a, testTokenLegalOfficer, http.MethodGet, "/api/v1/legal-referrals/review-queue", nil)
	queue := taxDecode[[]j12Referral](t, "legal officer queue", resp, http.StatusOK)
	requireJourneyEqual(t, "legal queue size", len(queue), 1)
	item := queue[0]
	requireJourneyEqual(t, "queued referral", item.Reference, f.referralRef)
	requireJourneyEqual(t, "queued question", item.Question, f.question)
	requireJourneyEqual(t, "queued revision", item.ApplicationRevision, 1)
	requireJourneyEqual(t, "queued application state", item.ApplicationState, "held")
	requireJourneyTrue(t, "queued holds", j12SortedJoin(item.Holds) == "legal_advice")
	requireJourneyTrue(t, "queued clock", item.ProcessingClock != nil &&
		item.ProcessingClock.State == "paused" && item.ProcessingClock.ActiveSeconds == 3600 &&
		item.ProcessingClock.OnHoldSeconds == 0 &&
		j12SortedJoin(item.ProcessingClock.HoldReasons) == "legal_advice")
}

func (f *j20Fixture) returnWhileReferred(t *testing.T) {
	t.Helper()
	f.a.clock.Set(testInstant.Add(2 * time.Hour))
	resp := journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/return",
		map[string]any{"revision": 1, "reason": f.returnReason})
	app := taxDecode[j12Application](t, "return while referred", resp, http.StatusOK)
	requireJourneyEqual(t, "returned state", app.State, "returned")
	requireJourneyEqual(t, "returned revision", app.Revision, 1)
	requireJourneyTrue(t, "returned clock paused for both reasons", app.ProcessingClock != nil &&
		app.ProcessingClock.State == "paused" && app.ProcessingClock.ActiveSeconds == 3600 &&
		app.ProcessingClock.OnHoldSeconds == 3600 &&
		j12SortedJoin(app.ProcessingClock.HoldReasons) == "applicant_evidence,legal_advice")
}

func (f *j20Fixture) reviseAndResubmit(t *testing.T) {
	t.Helper()
	f.a.clock.Set(testInstant.Add(4 * time.Hour))
	resp := journeyRequest(t, f.a, f.applicant, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/revise",
		map[string]any{"revision": 1, "profile": validIndividualProfile()})
	draft := taxDecode[j12Application](t, "revise to revision 2", resp, http.StatusOK)
	requireJourneyEqual(t, "revised state", draft.State, "draft")
	requireJourneyEqual(t, "revised revision", draft.Revision, 2)
	attachment := j12UploadEvidence(t, "upload second proof", f.a, f.applicant,
		j12EvidenceUpload{f.reference, j12ProofReference, 2, j12SecondProofContent})
	requireJourneyEqual(t, "second proof revision", attachment.Revision, 2)
	requireJourneyEqual(t, "second proof digest", attachment.SHA256, f.digest2)
	requireJourneyTrue(t, "fresh proof digest differs", f.digest2 != f.digest1)

	resp = journeyRequest(t, f.a, f.applicant, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/submit", map[string]any{"revision": 2})
	app := taxDecode[j12Application](t, "resubmit revision 2", resp, http.StatusOK)
	requireJourneyEqual(t, "resubmitted state", app.State, "held")
	requireJourneyEqual(t, "resubmitted revision", app.Revision, 2)
	requireJourneyEqual(t, "resubmitted holds", j12SortedJoin(app.Holds), "legal_advice")
	requireJourneyTrue(t, "resubmitted clock paused only for legal advice", app.ProcessingClock != nil &&
		app.ProcessingClock.State == "paused" && app.ProcessingClock.ActiveSeconds == 3600 &&
		app.ProcessingClock.OnHoldSeconds == 10800 &&
		j12SortedJoin(app.ProcessingClock.HoldReasons) == "legal_advice")
	resp = journeyRequest(t, f.a, "supervisor-a", http.MethodGet,
		"/api/v1/registrations/"+f.reference, nil)
	view := taxDecode[j12Application](t, "supervisor reads resubmitted application", resp, http.StatusOK)
	requireJourneyEqual(t, "open referral survives resubmission", len(view.LegalReferrals), 1)
	requireJourneyEqual(t, "open referral state", view.LegalReferrals[0].State, "open")
	requireJourneyEqual(t, "open referral revision", view.LegalReferrals[0].ApplicationRevision, 1)
	requireJourneyEqual(t, "open referral question", view.LegalReferrals[0].Question, f.question)
}

func (f *j20Fixture) refuseOpinions(t *testing.T) {
	t.Helper()
	f.a.clock.Set(testInstant.Add(5 * time.Hour))
	path := "/api/v1/legal-referrals/" + f.referralRef + "/opinion"
	valid := map[string]any{
		"revision": 2, "opinion": f.opinion,
		"evidence_references": []string{j12ProofReference},
		"attachment_digests":  map[string]string{j12ProofReference: f.digest2},
	}
	resp := journeyRequest(t, f.a, "supervisor-a", http.MethodPost, path, valid)
	j12ProblemDetail(t, "supervisor records opinion", resp, http.StatusForbidden)
	resp = journeyRequest(t, f.a, f.applicant, http.MethodPost, path, valid)
	j12ProblemDetail(t, "applicant records opinion", resp, http.StatusForbidden)
	resp = journeyRequest(t, f.a, testTokenLegalOfficer, http.MethodPost,
		"/api/v1/legal-referrals/missing-referral/opinion", valid)
	j12ProblemDetail(t, "unknown referral opinion", resp, http.StatusNotFound)

	resp = journeyRequest(t, f.a, testTokenLegalOfficer, http.MethodPost, path, map[string]any{
		"revision": 2, "evidence_references": []string{j12ProofReference},
		"attachment_digests": map[string]string{j12ProofReference: f.digest2},
	})
	j12FieldProblem(t, "opinion missing text", resp, http.StatusUnprocessableEntity, "/opinion", "missing")
	resp = journeyRequest(t, f.a, testTokenLegalOfficer, http.MethodPost, path, map[string]any{
		"revision": 2, "opinion": "   ", "evidence_references": []string{j12ProofReference},
		"attachment_digests": map[string]string{j12ProofReference: f.digest2},
	})
	j12FieldProblem(t, "opinion blank text", resp, http.StatusUnprocessableEntity, "/opinion", "blank")
	resp = journeyRequest(t, f.a, testTokenLegalOfficer, http.MethodPost, path, map[string]any{
		"revision": 2, "opinion": f.opinion,
		"attachment_digests": map[string]string{j12ProofReference: f.digest2},
	})
	j12FieldProblem(t, "opinion missing evidence", resp, http.StatusUnprocessableEntity, "/evidence_references", "missing")
	resp = journeyRequest(t, f.a, testTokenLegalOfficer, http.MethodPost, path, map[string]any{
		"revision": 2, "opinion": f.opinion, "evidence_references": []string{j12ProofReference},
	})
	j12FieldProblem(t, "opinion missing digests", resp, http.StatusUnprocessableEntity, "/attachment_digests", "invalid_format")
	resp = journeyRequest(t, f.a, testTokenLegalOfficer, http.MethodPost, path, map[string]any{
		"revision": 2, "opinion": f.opinion, "evidence_references": []string{j12ProofReference},
		"attachment_digests": map[string]string{j12ProofReference: "bad"},
	})
	j12FieldProblem(t, "opinion bad digest", resp, http.StatusUnprocessableEntity, "/attachment_digests", "invalid_format")
	stale := map[string]any{
		"revision": 1, "opinion": f.opinion, "evidence_references": []string{j12ProofReference},
		"attachment_digests": map[string]string{j12ProofReference: f.digest2},
	}
	resp = journeyRequest(t, f.a, testTokenLegalOfficer, http.MethodPost, path, stale)
	j12FieldProblem(t, "opinion stale revision", resp, http.StatusConflict, "/revision", "stale_revision")
	oldDigest := map[string]any{
		"revision": 2, "opinion": f.opinion, "evidence_references": []string{j12ProofReference},
		"attachment_digests": map[string]string{j12ProofReference: f.digest1},
	}
	resp = journeyRequest(t, f.a, testTokenLegalOfficer, http.MethodPost, path, oldDigest)
	j12FieldProblem(t, "opinion old revision digest", resp, http.StatusUnprocessableEntity, "/evidence", "unverified_evidence")
}

func (f *j20Fixture) recordOpinion(t *testing.T) {
	t.Helper()
	path := "/api/v1/legal-referrals/" + f.referralRef + "/opinion"
	body := map[string]any{
		"revision": 2, "opinion": f.opinion,
		"evidence_references": []string{j12ProofReference},
		"attachment_digests":  map[string]string{j12ProofReference: f.digest2},
	}
	resp := journeyRequest(t, f.a, testTokenLegalOfficer, http.MethodPost, path, body)
	referral := taxDecode[j12Referral](t, "record opinion", resp, http.StatusOK)
	requireJourneyEqual(t, "answered reference", referral.Reference, f.referralRef)
	requireJourneyEqual(t, "answered state", referral.State, "answered")
	requireJourneyEqual(t, "answered referral revision", referral.ApplicationRevision, 1)
	requireJourneyEqual(t, "answered question", referral.Question, f.question)
	requireJourneyEqual(t, "answered by", referral.AnsweredBy, "principal-legal-officer")
	requireJourneyEqual(t, "answered opinion", referral.Opinion, f.opinion)
	requireJourneyEqual(t, "answered evidence", strings.Join(referral.EvidenceReferences, ","), j12ProofReference)
	requireJourneyEqual(t, "answered digest", referral.AttachmentDigests[j12ProofReference], f.digest2)
	requireJourneyTrue(t, "answered at recorded", referral.AnsweredAt != nil)
	requireJourneyEqual(t, "answered application state", referral.ApplicationState, "submitted")
	requireJourneyEqual(t, "answered holds", j12SortedJoin(referral.Holds), "")
	requireJourneyTrue(t, "clock resumed with hold time retained", referral.ProcessingClock != nil &&
		referral.ProcessingClock.State == "active" && referral.ProcessingClock.ActiveSeconds == 3600 &&
		referral.ProcessingClock.OnHoldSeconds == 14400 &&
		len(referral.ProcessingClock.HoldReasons) == 0)

	resp = journeyRequest(t, f.a, testTokenLegalOfficer, http.MethodPost, path, body)
	j12FieldProblem(t, "repeat opinion", resp, http.StatusConflict, "/legal_referral", "legal_referral_conflict")
	resp = journeyRequest(t, f.a, testTokenLegalOfficer, http.MethodGet, "/api/v1/legal-referrals/review-queue", nil)
	queue := taxDecode[[]j12Referral](t, "legal officer queue after opinion", resp, http.StatusOK)
	requireJourneyEqual(t, "answered referral leaves queue", len(queue), 0)
}

func (f *j20Fixture) approveAndReadDossier(t *testing.T) {
	t.Helper()
	f.a.clock.Set(testInstant.Add(6 * time.Hour))
	resp := journeyRequest(t, f.a, "supervisor-a", http.MethodGet,
		"/api/v1/registrations/"+f.reference, nil)
	before := taxDecode[j12Application](t, "read resumed application", resp, http.StatusOK)
	requireJourneyEqual(t, "resumed state", before.State, "submitted")
	requireJourneyTrue(t, "resumed clock", before.ProcessingClock != nil &&
		before.ProcessingClock.State == "active" && before.ProcessingClock.ActiveSeconds == 7200 &&
		before.ProcessingClock.OnHoldSeconds == 14400 && before.ProcessingClock.ActiveHours == 2 &&
		before.ProcessingClock.OnHoldHours == 4 && len(before.ProcessingClock.HoldReasons) == 0)
	opinionEntry := j12RequireHistory(t, "resumed history", before.History, "legal_opinion_recorded", "principal-legal-officer")
	requireJourneyEqual(t, "opinion history reason", opinionEntry.Reason, f.opinion)
	requireJourneyEqual(t, "opinion history metadata", opinionEntry.Metadata["opinion"], any(f.opinion))

	resp = journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/approve", map[string]any{"revision": 2})
	completed := taxDecode[j12Application](t, "approve after opinion", resp, http.StatusOK)
	requireJourneyEqual(t, "completed state", completed.State, "completed")
	requireJourneyEqual(t, "completed revision", completed.Revision, 2)
	requireJourneyEqual(t, "completed holds", j12SortedJoin(completed.Holds), "")
	requireJourneyTrue(t, "taxpayer issued after opinion", completed.Taxpayer != nil &&
		completed.Taxpayer.TIN != "" && completed.Taxpayer.Status == "active" &&
		completed.Taxpayer.RegisteredOn == "2026-12-15" && completed.Party != "")
	requireJourneyTrue(t, "stopped clock", completed.ProcessingClock != nil &&
		completed.ProcessingClock.State == "stopped" && completed.ProcessingClock.ActiveSeconds == 7200 &&
		completed.ProcessingClock.OnHoldSeconds == 14400 && completed.ProcessingClock.ActiveHours == 2 &&
		completed.ProcessingClock.OnHoldHours == 4)
	for _, expected := range []struct{ action, actor string }{
		{"legal_referral_opened", "principal-supervisor-a"},
		{"legal_opinion_recorded", "principal-legal-officer"},
		{"application_approved", "principal-checker-a"},
		{"registration_completed", "principal-checker-a"},
	} {
		j12RequireHistory(t, "completed history", completed.History, expected.action, expected.actor)
	}

	resp = journeyRequest(t, f.a, testTokenAuditorA, http.MethodGet,
		"/api/v1/taxpayers/"+completed.Taxpayer.TIN, nil)
	dossier := taxDecode[j12Dossier](t, "read taxpayer dossier", resp, http.StatusOK)
	requireJourneyEqual(t, "dossier taxpayer", dossier.Taxpayer.TIN, completed.Taxpayer.TIN)
	requireJourneyEqual(t, "dossier referral count", len(dossier.LegalReferrals), 1)
	got := dossier.LegalReferrals[0]
	requireJourneyEqual(t, "dossier question", got.Question, f.question)
	requireJourneyEqual(t, "dossier opinion", got.Opinion, f.opinion)
	requireJourneyEqual(t, "dossier answered by", got.AnsweredBy, "principal-legal-officer")
	requireJourneyEqual(t, "dossier referral revision", got.ApplicationRevision, 1)
	requireJourneyEqual(t, "dossier evidence", strings.Join(got.EvidenceReferences, ","), j12ProofReference)
	requireJourneyEqual(t, "dossier current digest", got.AttachmentDigests[j12ProofReference], f.digest2)
	requireJourneyTrue(t, "dossier digest is not old digest", got.AttachmentDigests[j12ProofReference] != f.digest1)
	requireJourneyTrue(t, "dossier stopped clock", got.ProcessingClock != nil &&
		got.ProcessingClock.State == "stopped" && got.ProcessingClock.ActiveSeconds == 7200 &&
		got.ProcessingClock.OnHoldSeconds == 14400 && got.ProcessingClock.ActiveHours == 2 &&
		got.ProcessingClock.OnHoldHours == 4)
}

// TestJ20LegalReferralJourneyThroughHTTP follows a referred application across
// a correction and resubmission: the referral pauses the clock, remains open
// across the resubmission, rejects stale or old-revision evidence, accepts an
// opinion bound to the current revision, and the checker's decision proceeds.
func TestJ20LegalReferralJourneyThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "j20legal").url)
	f := &j20Fixture{
		t: t, a: a, applicant: testTokenApplicant1,
		question:     "Does the applicant's residence status qualify?",
		opinion:      "Residence status qualifies on the evidence supplied.",
		returnReason: "supply a clearer residence document",
		digest1:      j12Digest(j12FirstProofContent),
		digest2:      j12Digest(j12SecondProofContent),
	}
	f.reference = "draft-unknown"

	submitted := j20State{
		Application: "A:submitted@1:[]",
		Clock:       "active::0:0",
		Referrals:   "",
		Evidence:    "PROOF12345=attached:clean@1:" + f.digest1,
		History:     "application_submitted=principal-applicant-1@1",
		Notices:     "",
		Records:     "0:",
	}
	referred := j20State{
		Application: "A:held@1:[legal_advice]",
		Clock:       "paused:legal_advice:3600:0",
		Referrals:   "open@1:principal-supervisor-a>:::",
		Evidence:    submitted.Evidence,
		History:     submitted.History + ",legal_referral_opened=principal-supervisor-a@1",
		Notices:     "legal_advice_referred=legal_officer",
		Records:     "0:",
	}
	returned := j20State{
		Application: "A:returned@1:[]",
		Clock:       "paused:applicant_evidence,legal_advice:3600:3600",
		Referrals:   referred.Referrals,
		Evidence:    submitted.Evidence,
		History:     referred.History + ",application_returned=principal-checker-a@1",
		Notices:     referred.Notices,
		Records:     "0:",
	}
	resubmitted := j20State{
		Application: "A:held@2:[legal_advice]",
		Clock:       "paused:legal_advice:3600:10800",
		Referrals:   referred.Referrals,
		Evidence:    submitted.Evidence + ",PROOF12345=attached:clean@2:" + f.digest2,
		History:     returned.History + ",application_revision_started=principal-applicant-1@2,application_submitted=principal-applicant-1@2,application_held=principal-applicant-1@2",
		Notices:     referred.Notices,
		Records:     "0:",
	}
	answered := j20State{
		Application: "A:submitted@2:[]",
		Clock:       "active::3600:14400",
		Referrals:   "answered@1:principal-supervisor-a>principal-legal-officer:" + f.digest2 + ":PROOF12345:" + f.opinion,
		Evidence:    resubmitted.Evidence,
		History:     resubmitted.History + ",legal_opinion_recorded=principal-legal-officer@2,application_submitted=principal-legal-officer@2",
		Notices:     "legal_advice_referred=legal_officer,legal_advice_returned=principal-supervisor-a",
		Records:     "0:",
	}
	completed := j20State{
		Application: "A:completed@2:[]",
		Clock:       "stopped::7200:14400",
		Referrals:   answered.Referrals,
		Evidence:    resubmitted.Evidence,
		History:     answered.History + ",application_approved=principal-checker-a@2,registration_completed=principal-checker-a@2",
		Notices:     answered.Notices,
		Records:     "1:active",
	}

	steps := []struct {
		name string
		act  func(*testing.T)
		want j20State
	}{
		{"the applicant submits revision 1 with a clean proof", f.submitRevisionOne, submitted},
		{"refused referrals name their field or rule, and the supervisor refers revision 1 and pauses the clock", f.refuseReferralAndOpen, referred},
		{"the checker returns the application while the referral stays open and the clock pauses for both reasons", f.returnWhileReferred, returned},
		{"the owner revises to revision 2 with fresh evidence and resubmits into the open legal hold", f.reviseAndResubmit, resubmitted},
		{"invalid opinions, stale revisions and the old revision digest are refused and change nothing", f.refuseOpinions, resubmitted},
		{"the legal officer records an opinion bound to the current revision and evidence", f.recordOpinion, answered},
		{"the checker approves and the dossier retains the opinion with its stopped clock", f.approveAndReadDossier, completed},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		if got := f.snapshot(t); got != step.want {
			t.Fatalf("%s: state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

// --- J21: senior escalation and dual sign-off ------------------------------

type j21State struct {
	Application string
	Events      string
	Records     string
}

type j21Fixture struct {
	t         *testing.T
	a         *app
	applicant string
	reference string
	reason    string
}

func (f *j21Fixture) snapshot(t *testing.T) j21State {
	t.Helper()
	return j21State{
		Application: readJSONString(t, f.a.store,
			`SELECT office||':'||state||'@'||revision||':['||COALESCE((SELECT string_agg(h,',' ORDER BY h) FROM unnest(holds) h),'')||']:'||escalated_by||':'||partial_approver
			 FROM party_application WHERE reference=$1`, f.reference),
		Events: readJSONString(t, f.a.store,
			`SELECT COALESCE((SELECT string_agg(action||'='||actor||'@'||target_revision, ',' ORDER BY id)
			 FROM history_record WHERE target=$1 AND action IN ('application_submitted','application_escalated','senior_partial_approval','application_approved','registration_completed')),'')`, f.reference),
		Records: readJSONString(t, f.a.store,
			`SELECT (SELECT count(*) FROM taxpayer)::text||':'||(SELECT count(DISTINCT tin) FROM taxpayer)::text||':'||
			 COALESCE((SELECT t.status||':'||to_char(t.registered_on,'YYYY-MM-DD') FROM taxpayer t JOIN party_application a ON a.party_ref=t.party WHERE a.reference=$1),'')`, f.reference),
	}
}

func (f *j21Fixture) submit(t *testing.T) {
	t.Helper()
	draft := journeyCreateDraft(t, f.a, f.applicant, "individual", validIndividualProfile())
	f.reference = draft.Reference
	resp := journeyRequest(t, f.a, f.applicant, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/submit", map[string]any{"revision": 1})
	app := taxDecode[j12Application](t, "submit individual", resp, http.StatusOK)
	requireJourneyEqual(t, "submitted state", app.State, "submitted")
	requireJourneyEqual(t, "submitted holds", j12SortedJoin(app.Holds), "")
	requireJourneyTrue(t, "no taxpayer before escalation", app.Taxpayer == nil)
}

func (f *j21Fixture) refuseEscalations(t *testing.T) {
	t.Helper()
	path := "/api/v1/registrations/" + f.reference + "/escalate"
	resp := journeyRequest(t, f.a, testTokenMakerA, http.MethodPost, path,
		map[string]any{"revision": 1, "reason": f.reason})
	j12ProblemDetail(t, "maker escalates", resp, http.StatusForbidden)
	resp = journeyRequest(t, f.a, f.applicant, http.MethodPost, path,
		map[string]any{"revision": 1, "reason": f.reason})
	j12ProblemDetail(t, "applicant escalates", resp, http.StatusForbidden)
	resp = journeyRequest(t, f.a, testTokenSupervisorB, http.MethodPost, path,
		map[string]any{"revision": 1, "reason": f.reason})
	j12ProblemDetail(t, "wrong office supervisor escalates", resp, http.StatusNotFound)
	resp = journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost, path, map[string]any{"revision": 1})
	j12FieldProblem(t, "escalation missing reason", resp, http.StatusUnprocessableEntity, "/reason", "invalid")
	resp = journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost, path,
		map[string]any{"revision": 1, "reason": "   "})
	j12FieldProblem(t, "escalation blank reason", resp, http.StatusUnprocessableEntity, "/reason", "invalid")
	resp = journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost, path,
		map[string]any{"revision": 1, "reason": "tiny"})
	j12FieldProblem(t, "escalation short reason", resp, http.StatusUnprocessableEntity, "/reason", "invalid")
	resp = journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost, path,
		map[string]any{"revision": 2, "reason": f.reason})
	j12FieldProblem(t, "escalation stale revision", resp, http.StatusConflict, "/revision", "stale_revision")
}

func (f *j21Fixture) escalate(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/escalate",
		map[string]any{"revision": 1, "reason": f.reason})
	app := taxDecode[j12Application](t, "escalate application", resp, http.StatusOK)
	requireJourneyEqual(t, "escalated state", app.State, "held")
	requireJourneyEqual(t, "escalated holds", j12SortedJoin(app.Holds), "senior_review")
	requireJourneyTrue(t, "escalated without TIN", app.Taxpayer == nil)
	entry := j12RequireHistory(t, "escalated history", app.History, "application_escalated", "principal-checker-a")
	requireJourneyEqual(t, "escalation reason", entry.Reason, f.reason)
}

func (f *j21Fixture) readQueues(t *testing.T) {
	t.Helper()
	for _, token := range []string{"senior-a1", "senior-a2"} {
		resp := journeyRequest(t, f.a, token, http.MethodGet, "/api/v1/registrations/senior-queue", nil)
		queue := taxDecode[[]j12Application](t, "senior queue "+token, resp, http.StatusOK)
		requireJourneyEqual(t, "senior queue size "+token, len(queue), 1)
		requireJourneyEqual(t, "queued application "+token, queue[0].Reference, f.reference)
		requireJourneyEqual(t, "queued state "+token, queue[0].State, "held")
	}
	for _, token := range []string{testTokenCheckerA, testTokenMakerA, f.applicant} {
		resp := journeyRequest(t, f.a, token, http.MethodGet, "/api/v1/registrations/senior-queue", nil)
		j12ProblemDetail(t, "unauthorised senior queue "+token, resp, http.StatusForbidden)
	}
	resp := journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/escalate",
		map[string]any{"revision": 1, "reason": f.reason})
	j12FieldProblem(t, "repeat escalation", resp, http.StatusConflict, "/state", "invalid_state")
}

func (f *j21Fixture) refusePlainApproval(t *testing.T) {
	t.Helper()
	for _, token := range []string{testTokenCheckerA, testTokenMakerA, f.applicant} {
		resp := journeyRequest(t, f.a, token, http.MethodPost,
			"/api/v1/registrations/"+f.reference+"/approve", map[string]any{"revision": 1})
		j12ProblemDetail(t, "unauthorised approval "+token, resp, http.StatusForbidden)
	}
}

func (f *j21Fixture) firstSeniorApproval(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, "senior-a1", http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/approve", map[string]any{"revision": 1})
	app := taxDecode[j12Application](t, "first senior approval", resp, http.StatusOK)
	requireJourneyEqual(t, "partial state", app.State, "held")
	requireJourneyEqual(t, "partial holds", j12SortedJoin(app.Holds), "senior_review")
	requireJourneyTrue(t, "no TIN after first senior", app.Taxpayer == nil)
	j12RequireHistory(t, "partial history", app.History, "senior_partial_approval", "principal-senior-a1")

	for _, token := range []string{"senior-a1", "senior-a2"} {
		resp := journeyRequest(t, f.a, token, http.MethodGet, "/api/v1/registrations/senior-queue", nil)
		queue := taxDecode[[]j12Application](t, "partial senior queue "+token, resp, http.StatusOK)
		requireJourneyEqual(t, "partial queue size "+token, len(queue), 1)
		requireJourneyEqual(t, "partial queued application "+token, queue[0].Reference, f.reference)
	}
}

func (f *j21Fixture) refuseSecondSignatureFromSameSenior(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, "senior-a1", http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/approve", map[string]any{"revision": 1})
	j12ProblemDetail(t, "same senior approves twice", resp, http.StatusForbidden)
}

func (f *j21Fixture) secondSeniorApproval(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, "senior-a2", http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/approve", map[string]any{"revision": 1})
	app := taxDecode[j12Application](t, "second senior approval", resp, http.StatusOK)
	requireJourneyEqual(t, "completed state", app.State, "completed")
	requireJourneyEqual(t, "completed holds", j12SortedJoin(app.Holds), "")
	requireJourneyTrue(t, "one TIN issued", app.Taxpayer != nil && app.Taxpayer.TIN != "" &&
		app.Taxpayer.Status == "active" && app.Taxpayer.RegisteredOn == "2026-12-15" && app.Party != "")
	requireJourneyEqual(t, "stored TIN", readJSONString(t, f.a.store,
		`SELECT t.tin FROM taxpayer t JOIN party_application a ON a.party_ref=t.party WHERE a.reference=$1`, f.reference), app.Taxpayer.TIN)
	for _, expected := range []struct{ action, actor string }{
		{"application_escalated", "principal-checker-a"},
		{"senior_partial_approval", "principal-senior-a1"},
		{"application_approved", "principal-senior-a2"},
		{"registration_completed", "principal-senior-a2"},
	} {
		j12RequireHistory(t, "completed history", app.History, expected.action, expected.actor)
	}
	for _, token := range []string{"senior-a1", "senior-a2"} {
		resp := journeyRequest(t, f.a, token, http.MethodGet, "/api/v1/registrations/senior-queue", nil)
		queue := taxDecode[[]j12Application](t, "completed senior queue "+token, resp, http.StatusOK)
		requireJourneyEqual(t, "completed queue size "+token, len(queue), 0)
	}
}

// TestJ21SeniorEscalationJourneyThroughHTTP follows an independent checker's
// escalation through the senior queue, a partial first senior approval, a
// refused repeat by the same senior, and a different senior's completion with
// exactly one taxpayer and TIN.
func TestJ21SeniorEscalationJourneyThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "j21senior").url)
	f := &j21Fixture{
		t: t, a: a, applicant: testTokenApplicant1,
		reason: "Large and sensitive case needs senior sign-off",
	}
	f.reference = "draft-unknown"

	submitted := j21State{
		Application: "A:submitted@1:[]::",
		Events:      "application_submitted=principal-applicant-1@1",
		Records:     "0:0:",
	}
	escalated := j21State{
		Application: "A:held@1:[senior_review]:principal-checker-a:",
		Events:      submitted.Events + ",application_escalated=principal-checker-a@1",
		Records:     "0:0:",
	}
	partial := j21State{
		Application: "A:held@1:[senior_review]:principal-checker-a:principal-senior-a1",
		Events:      escalated.Events + ",senior_partial_approval=principal-senior-a1@1",
		Records:     "0:0:",
	}
	completed := j21State{
		Application: "A:completed@1:[]:principal-checker-a:principal-senior-a1",
		Events:      partial.Events + ",application_approved=principal-senior-a2@1,registration_completed=principal-senior-a2@1",
		Records:     "1:1:active:2026-12-15",
	}

	steps := []struct {
		name string
		act  func(*testing.T)
		want j21State
	}{
		{"the applicant submits an individual application", f.submit, submitted},
		{"refused escalations name their field or rule and change nothing", f.refuseEscalations, submitted},
		{"the independent checker escalates it into the senior review hold", f.escalate, escalated},
		{"the senior queue lists it for both seniors and refuses everyone else and a repeat escalation", f.readQueues, escalated},
		{"a plain checker, maker and applicant cannot approve an escalated application", f.refusePlainApproval, escalated},
		{"the first senior approval is partial and still holds the application", f.firstSeniorApproval, partial},
		{"the same senior cannot approve it twice", f.refuseSecondSignatureFromSameSenior, partial},
		{"a different senior approves and exactly one taxpayer and TIN are issued", f.secondSeniorApproval, completed},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		if got := f.snapshot(t); got != step.want {
			t.Fatalf("%s: state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

// --- J22: high risk score, alerts, site visit, supervisor approval ---------

type j22State struct {
	Application string
	SharedBank  string
	Signals     string
	Candidates  string
	Scores      string
	Alerts      string
	Evidence    string
	Taxpayers   string
}

type j22Fixture struct {
	t             *testing.T
	a             *app
	holder        approvedTaxpayer
	applicant     string
	profile       map[string]any
	reference     string
	duplicateNote string
}

func (f *j22Fixture) snapshot(t *testing.T) j22State {
	t.Helper()
	return j22State{
		Application: readJSONString(t, f.a.store,
			`SELECT office||':'||state||'@'||revision||':['||COALESCE((SELECT string_agg(h,',' ORDER BY h) FROM unnest(holds) h),'')||']'
			 FROM party_application WHERE reference=$1`, f.reference),
		SharedBank: readJSONString(t, f.a.store,
			`SELECT COALESCE((SELECT string_agg(CASE WHEN shared THEN 'true' ELSE 'false' END||':'||
			 CASE WHEN cleared THEN 'true' ELSE 'false' END||':'||COALESCE(confirmation_reference,''), ',' ORDER BY reference)
			 FROM shared_bank_request WHERE application=$1),'')`, f.reference),
		Signals: readJSONString(t, f.a.store,
			`SELECT COALESCE((SELECT string_agg(signal_type||'='||severity||':'||state, ',' ORDER BY signal_type)
			 FROM risk_signal WHERE application=$1),'')`, f.reference),
		Candidates: readJSONString(t, f.a.store,
			`SELECT COALESCE((SELECT string_agg(criterion||':'||match_band||':'||resolution||':'||COALESCE(reviewer,''), ',' ORDER BY criterion)
			 FROM review_candidate WHERE application=$1 AND revision=1),'')`, f.reference),
		Scores: readJSONString(t, f.a.store,
			`SELECT COALESCE((SELECT string_agg(stage||'='||tier||':'||total||':'||jsonb_array_length(contributions), ',' ORDER BY stage)
			 FROM application_risk_score WHERE application=$1 AND application_revision=1),'')`, f.reference),
		Alerts: readJSONString(t, f.a.store,
			`SELECT COALESCE((SELECT string_agg(recipient||'='||count, ',' ORDER BY recipient)
			 FROM (SELECT recipient, count(*)::text AS count FROM entry_risk_alert
			       WHERE application=$1 AND application_revision=1 GROUP BY recipient) grouped),'')`, f.reference),
		Evidence: readJSONString(t, f.a.store,
			`SELECT COALESCE((SELECT string_agg(reference||'='||review_state||':'||scan, ',' ORDER BY reference)
			 FROM application_evidence WHERE application=$1 AND revision=1 AND review_state<>'superseded'),'')`, f.reference),
		Taxpayers: readJSONString(t, f.a.store,
			`SELECT (SELECT count(*) FROM taxpayer)::text||':'||(SELECT count(DISTINCT tin) FROM taxpayer)::text||':'||
			 COALESCE((SELECT t.status||':'||to_char(t.registered_on,'YYYY-MM-DD') FROM taxpayer t JOIN party_application a ON a.party_ref=t.party WHERE a.reference=$1),'')`, f.reference),
	}
}

func (f *j22Fixture) submitSharedBankApplication(t *testing.T) {
	t.Helper()
	draft := journeyCreateDraft(t, f.a, f.applicant, "individual", f.profile)
	f.reference = draft.Reference
	attachment := j12UploadEvidence(t, "attach bank confirmation letter", f.a, f.applicant,
		j12EvidenceUpload{f.reference, j12BankConfirmationProof, 1, j12BankLetterContent})
	requireJourneyEqual(t, "bank letter review state", attachment.ReviewState, "attached")
	requireJourneyEqual(t, "bank letter clean", attachment.Verified, true)

	resp := journeyRequest(t, f.a, f.applicant, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/submit", map[string]any{"revision": 1})
	app := taxDecode[j12Application](t, "submit shared bank application", resp, http.StatusOK)
	requireJourneyEqual(t, "shared bank state", app.State, "held")
	requireJourneyEqual(t, "shared bank holds", j12SortedJoin(app.Holds), "possible_match")
	requireJourneyTrue(t, "no TIN before approval", app.Taxpayer == nil && app.Party == "")
	requireJourneyTrue(t, "owner sees shared bank status", app.SharedBank != nil &&
		app.SharedBank.Shared && !app.SharedBank.Cleared && app.SharedBank.RequiresBankConfirmation)
	requireJourneyTrue(t, "risk preview from trade rules", app.RiskPreview != nil &&
		app.RiskPreview.Band == "review" &&
		strings.Join(app.RiskPreview.Reasons, ",") == "new_importer_expected_refund")
	requireJourneyEqual(t, "applicant cannot see candidates", len(app.Candidates), 0)
	journeyAssertNotContains(t, "owner response", string(resp.Body),
		f.holder.Party, f.holder.TIN, "review_signals", "bank_reference_equal", "name_equal")
}

func (f *j22Fixture) resolveDuplicate(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, testTokenCheckerA2, http.MethodGet,
		"/api/v1/registrations/"+f.reference, nil)
	view := taxDecode[j12Application](t, "checker reads shared bank application", resp, http.StatusOK)
	requireJourneyEqual(t, "blocking candidate count", len(view.Candidates), 1)
	candidates := append([]journeyCandidate(nil), view.Candidates...)
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Criterion < candidates[j].Criterion })
	for _, candidate := range candidates {
		requireJourneyEqual(t, "candidate band "+candidate.Criterion, candidate.MatchBand, "blocking")
		requireJourneyEqual(t, "candidate resolution "+candidate.Criterion, candidate.Resolution, "open")
		resp = journeyRequest(t, f.a, testTokenCheckerA2, http.MethodPost,
			"/api/v1/registrations/"+f.reference+"/candidates/"+candidate.CandidateReference+"/resolve",
			map[string]any{"revision": 1, "resolution": "distinct", "reason": f.duplicateNote})
		view = taxDecode[j12Application](t, "resolve candidate "+candidate.Criterion, resp, http.StatusOK)
	}
	requireJourneyEqual(t, "resolved state", view.State, "submitted")
	requireJourneyEqual(t, "resolved holds", j12SortedJoin(view.Holds), "")
	requireJourneyEqual(t, "resolved candidates", len(view.Candidates), 1)
	for _, resolved := range view.Candidates {
		requireJourneyEqual(t, "resolved resolution "+resolved.Criterion, resolved.Resolution, "distinct")
		requireJourneyEqual(t, "resolved reviewer "+resolved.Criterion, resolved.Reviewer, "principal-checker-a2")
		requireJourneyEqual(t, "resolved reason "+resolved.Criterion, resolved.ResolutionReason, f.duplicateNote)
		requireJourneyTrue(t, "resolved signature recorded", resolved.ResolutionSignature != "")
	}
}

func (f *j22Fixture) readRiskPages(t *testing.T) {
	t.Helper()
	path := "/api/v1/registrations/" + f.reference + "/risk-assessments"
	resp := journeyRequest(t, f.a, f.applicant, http.MethodGet, path, nil)
	j12ProblemDetail(t, "applicant reads risk page", resp, http.StatusForbidden)
	resp = journeyRequest(t, f.a, testTokenCheckerA, http.MethodGet, path+"?format=html", nil)
	j12ProblemDetail(t, "checker reads risk page", resp, http.StatusForbidden)
	resp = journeyRequest(t, f.a, testTokenSupervisorB, http.MethodGet, path, nil)
	j12ProblemDetail(t, "wrong office supervisor reads risk page", resp, http.StatusNotFound)

	resp = journeyRequest(t, f.a, "supervisor-a", http.MethodGet, path, nil)
	scores := taxDecode[[]j12Risk](t, "supervisor risk scores", resp, http.StatusOK)
	requireJourneyEqual(t, "risk score count", len(scores), 1)
	score := scores[0]
	requireJourneyEqual(t, "risk application", score.Application, f.reference)
	requireJourneyEqual(t, "risk application revision", score.ApplicationRevision, 1)
	requireJourneyEqual(t, "risk stage", score.Stage, "submission")
	requireJourneyEqual(t, "risk tier", score.Tier, "HIGH")
	requireJourneyEqual(t, "risk total", score.Total, 70)
	requireJourneyEqual(t, "risk rule", score.RuleID, "risk.evaluate")
	requireJourneyTrue(t, "risk pack version", score.PackVersion != "")
	requireJourneyEqual(t, "risk contribution count", len(score.Contributions), 3)
	j12RequireContribution(t, "risk score", score.Contributions, "shared_bank_reference", 1, 30)
	j12RequireContribution(t, "risk score", score.Contributions, "shared_physical_address", 1, 10)
	j12RequireContribution(t, "risk score", score.Contributions, "new_importer_expected_refund", 1, 30)
	requireJourneyEqual(t, "risk response cache control", resp.Header.Get("Cache-Control"), "no-store")
	journeyAssertNotContains(t, "risk score response", string(resp.Body),
		j12BankReference, f.holder.Party, f.holder.TIN, "Ada Lovelace", "SHELL01", j12ProofReference)

	resp = journeyRequest(t, f.a, "supervisor-a", http.MethodGet, path+"?format=html", nil)
	requireJourneyEqual(t, "risk page status", resp.Status, http.StatusOK)
	requireJourneyTrue(t, "risk page content type", strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html"))
	requireJourneyEqual(t, "risk page cache control", resp.Header.Get("Cache-Control"), "no-store")
	j12RequireContains(t, "risk page", string(resp.Body),
		"Revision 1", "submission", "HIGH risk · 70 points", "Shared bank reference",
		"Shared physical address", "New importer expecting a refund", "risk.evaluate")
	journeyAssertNotContains(t, "risk page", string(resp.Body),
		j12BankReference, f.holder.Party, f.holder.TIN, "Ada Lovelace", "SHELL01", j12ProofReference)

	requireJourneyEqual(t, "risk review reads audited", readJSONCount(t, f.a.store,
		`SELECT count(*) FROM audit_record WHERE action='protected_read' AND target=$1 AND reason='risk_review'`, f.reference), int64(2))
	requireJourneyEqual(t, "risk review refusals audited", readJSONCount(t, f.a.store,
		`SELECT count(*) FROM audit_record WHERE action='refusal' AND target='risk_assessment'`), int64(3))
}

func (f *j22Fixture) refuseRoleAndUnverifiedVisit(t *testing.T) {
	t.Helper()
	policyPath := "/api/v1/registrations/" + f.reference + "/approval-policy"
	for _, tc := range []struct {
		token  string
		barred bool
	}{
		{testTokenCheckerA, true},
		{testTokenCheckerSupervisorA, false},
		{testTokenMakerA, true},
	} {
		resp := journeyRequest(t, f.a, tc.token, http.MethodGet, policyPath, nil)
		policy := taxDecode[j12ApprovalPolicy](t, "approval policy "+tc.token, resp, http.StatusOK)
		requireJourneyEqual(t, "policy tier "+tc.token, policy.Tier, "HIGH")
		requireJourneyEqual(t, "policy requirements "+tc.token, strings.Join(policy.Requirements, ","),
			"independent checker,supervisor role,verified site visit")
		requireJourneyEqual(t, "policy barred "+tc.token, policy.Barred, tc.barred)
	}
	resp := journeyRequest(t, f.a, f.applicant, http.MethodGet, policyPath, nil)
	j12ProblemDetail(t, "applicant reads approval policy", resp, http.StatusForbidden)

	approvePath := "/api/v1/registrations/" + f.reference + "/approve"
	resp = journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost, approvePath, map[string]any{"revision": 1})
	j12FieldProblem(t, "plain checker approves high risk", resp, http.StatusForbidden, "/roles", "supervisor_role_required")
	requireJourneyEqual(t, "role refusal audited", readJSONCount(t, f.a.store,
		`SELECT count(*) FROM audit_record WHERE target=$1 AND action='refusal' AND reason='supervisor_role_required' AND office='A'`, f.reference), int64(1))
	resp = journeyRequest(t, f.a, testTokenCheckerSupervisorA, http.MethodPost, approvePath, map[string]any{"revision": 1})
	j12FieldProblem(t, "high risk without visit", resp, http.StatusUnprocessableEntity, "/evidence", "site_visit_required")
}

func (f *j22Fixture) attachUnverifiedVisit(t *testing.T) {
	t.Helper()
	attachment := j12UploadEvidence(t, "attach site visit", f.a, f.applicant,
		j12EvidenceUpload{f.reference, j12SiteVisitProof, 1, j12VisitProofContent})
	requireJourneyEqual(t, "site visit review state", attachment.ReviewState, "attached")
	requireJourneyEqual(t, "site visit clean", attachment.Verified, true)
	resp := journeyRequest(t, f.a, testTokenCheckerSupervisorA, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/approve", map[string]any{"revision": 1})
	j12FieldProblem(t, "attached unverified visit", resp, http.StatusUnprocessableEntity, "/evidence", "site_visit_required")
}

func (f *j22Fixture) verifyVisitAndRefuseConfirmation(t *testing.T) {
	t.Helper()
	attachment := j12VerifyEvidence(t, "verify site visit", f.a, testTokenCheckerA,
		j12EvidenceVerify{f.reference, j12SiteVisitProof, 1, 1})
	requireJourneyEqual(t, "verified site visit state", attachment.ReviewState, "verified")
	requireJourneyEqual(t, "verified site visit clean", attachment.Verified, true)

	approvePath := "/api/v1/registrations/" + f.reference + "/approve"
	resp := journeyRequest(t, f.a, testTokenCheckerSupervisorA, http.MethodPost, approvePath, map[string]any{"revision": 1})
	j12FieldProblem(t, "missing bank confirmation", resp, http.StatusConflict, "/bank_confirmation_reference", "bank_confirmation_required")
	resp = journeyRequest(t, f.a, testTokenCheckerSupervisorA, http.MethodPost, approvePath,
		map[string]any{"revision": 1, "bank_confirmation_reference": "BAD"})
	j12FieldProblem(t, "malformed bank confirmation", resp, http.StatusUnprocessableEntity, "/bank_confirmation_reference", "invalid_format")
	resp = journeyRequest(t, f.a, testTokenCheckerSupervisorA, http.MethodPost, approvePath,
		map[string]any{"revision": 1, "bank_confirmation_reference": "MISSING12345"})
	j12FieldProblem(t, "unattached bank confirmation", resp, http.StatusUnprocessableEntity, "/evidence", "unverified_evidence")
}

func (f *j22Fixture) approveHighRisk(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, testTokenCheckerSupervisorA, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/approve",
		map[string]any{"revision": 1, "bank_confirmation_reference": j12BankConfirmationProof})
	app := taxDecode[j12Application](t, "approve high risk", resp, http.StatusOK)
	requireJourneyEqual(t, "completed state", app.State, "completed")
	requireJourneyEqual(t, "completed holds", j12SortedJoin(app.Holds), "")
	requireJourneyTrue(t, "taxpayer issued", app.Taxpayer != nil && app.Taxpayer.TIN != "" &&
		app.Taxpayer.Status == "active" && app.Taxpayer.RegisteredOn == "2026-12-15" && app.Party != "")
	requireJourneyTrue(t, "shared bank cleared", app.SharedBank != nil &&
		app.SharedBank.Shared && app.SharedBank.Cleared && !app.SharedBank.RequiresBankConfirmation)
	requireJourneyTrue(t, "final review risk", app.Risk != nil && app.Risk.Band == "review" &&
		strings.Join(app.Risk.Reasons, ",") == "new_importer_expected_refund")
	requireJourneyTrue(t, "review delivery returned", app.RiskDelivery != nil &&
		app.RiskDelivery.EventReference != "" && app.RiskDelivery.TraderID == app.Taxpayer.TIN &&
		strings.Join(app.RiskDelivery.Reasons, ",") == "new_importer_expected_refund" &&
		app.RiskDelivery.Attempts == 1 && app.RiskDelivery.ReceiptReference != "")
	j12RequireHistory(t, "approved history", app.History, "application_approved", "principal-checker-supervisor-a")
}

// TestJ22HighRiskJourneyThroughHTTP follows a new individual applicant whose
// shared bank reference, shared physical address and refund intent reach HIGH
// risk: the submission scores 70, raises one alert per recipient before any TIN
// and holds the duplicate comparison; the candidate is resolved distinct; the
// supervisor sees the score and reasons on the risk page; a plain checker
// cannot approve; an unverified or missing site visit and missing bank
// confirmation are refused; and the independent checker-supervisor approves
// with a verified visit, clearing the shared bank and allocating one TIN.
func TestJ22HighRiskJourneyThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "j22highrisk").url)
	holder := registerAndApproveTaxpayer(t, a, registrationSetup{})
	f := &j22Fixture{
		t: t, a: a, holder: holder, applicant: testTokenApplicant2,
		profile: j22TargetProfile(), duplicateNote: "Separate companies confirmed",
	}
	f.reference = "draft-unknown"

	submitted := j22State{
		Application: "A:held@1:[possible_match]",
		SharedBank:  "true:false:",
		Signals:     "shared_bank_reference=elevated:queued,shared_physical_address=advisory:queued",
		Candidates:  "name_equal:blocking:open:",
		Scores:      "submission=HIGH:70:3",
		Alerts:      "compliance=1,customs=1",
		Evidence:    "BANKCONFIRM01=attached:clean",
		Taxpayers:   "1:1:",
	}
	resolved := submitted
	resolved.Application = "A:submitted@1:[]"
	resolved.Candidates = "name_equal:blocking:distinct:principal-checker-a2"
	visitAttached := submitted
	visitAttached.Application = resolved.Application
	visitAttached.Candidates = resolved.Candidates
	visitAttached.Evidence = "BANKCONFIRM01=attached:clean,SITEVISIT=attached:clean"
	visitVerified := visitAttached
	visitVerified.Evidence = "BANKCONFIRM01=attached:clean,SITEVISIT=verified:clean"
	completed := visitVerified
	completed.Application = "A:completed@1:[]"
	completed.SharedBank = "true:true:" + j12BankConfirmationProof
	completed.Signals = "shared_bank_reference=elevated:cleared,shared_physical_address=advisory:queued"
	completed.Scores = "approval=HIGH:70:3,submission=HIGH:70:3"
	completed.Taxpayers = "2:2:active:2026-12-15"

	steps := []struct {
		name string
		act  func(*testing.T)
		want j22State
	}{
		{"the applicant submits with the shared bank and raises the HIGH score and one alert per recipient before any TIN", f.submitSharedBankApplication, submitted},
		{"the blocking duplicate comparison is resolved distinct by an independent checker", f.resolveDuplicate, resolved},
		{"the supervisor reads the score and reasons while other roles are refused and audited", f.readRiskPages, resolved},
		{"approval policy shows the supervisor requirement and a plain checker cannot approve", f.refuseRoleAndUnverifiedVisit, resolved},
		{"an attached but unverified site visit still blocks approval", f.attachUnverifiedVisit, visitAttached},
		{"a verified site visit still requires a valid attached bank confirmation", f.verifyVisitAndRefuseConfirmation, visitVerified},
		{"the checker-supervisor approves, clears the shared bank and issues one TIN", f.approveHighRisk, completed},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		if got := f.snapshot(t); got != step.want {
			t.Fatalf("%s: state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

func j22TargetProfile() map[string]any {
	profile := validIndividualProfile()
	profile["identity"] = map[string]any{
		"document_kind":   "passport",
		"issuing_country": "AWAY",
		"document_number": "AB123456",
		"document_expiry": "2028-01-01",
	}
	profile["contact"] = map[string]any{"email": "ada.second@example.test", "phone": "+12345679"}
	profile["import_intent"] = true
	profile["export_intent"] = false
	profile["expected_refund"] = "50000.00"
	profile["bank_reference"] = j12BankReference
	return profile
}
