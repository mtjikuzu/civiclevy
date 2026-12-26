# Roadmap: PRD v1.2 onto the build

The product reference is the Registry PRD v1.2 (private, held outside this repository), which defines REG-001 to REG-050.
The build contract is [the registry build pack](registry-build-pack.md) (R1 to R14) plus [ARCHITECTURE.md](../ARCHITECTURE.md).
This file maps one onto the other and defines the extended backlog (E0 to E16) that follows R14b.

## Precedence

1. ARCHITECTURE.md and the build pack win on architecture, data model and scope for R1 to R14.
2. The PRD defines behaviour for the extended backlog; each E item names the REG ids it implements.
3. Every Given/When/Then case under a named REG id becomes at least one automated test.
4. Where the PRD names a mechanism the build does not use (for example bitemporal tables, the canonical 24-table schema or a specific HTTP status), implement the behaviour on the existing design and record the difference in the item's pull request.

## Decisions

- **Country.** The working country pack stays the fictional Republic of Example, so nothing claims to be legally current.
  The PRD's 16-state SADC cohort (section 7.2) is a later goal; any pack built from it is labelled illustrative and is not part of this backlog.
- **Pack format.** Packs stay JSON, validated and checksummed at startup as today; the PRD's YAML is a representation choice that needs no new dependency now.
- **Rule language.** Most jurisdiction rules are typed tables in the pack: thresholds, segmentation bands, filing frequencies, risk tiers.
  A small expression language is used only where a table cannot express the rule, mainly transition guards and eligibility conditions.
  That language is CEL ([cel-expr/cel-go](https://github.com/cel-expr/cel-go)): expressions are type-checked when the pack loads, have no I/O, and run under a cost limit.
  CEL is added once, in E0, and is the only new dependency this backlog allows.

- **Tier 2 approval (REG-021, REG-017).** A definitive automated match clears a Tier 2 change on its own. A failed or inconclusive check sends the change to an independent reviewer who needs documentary evidence to approve it. Tier 3 always requires independent approval. No contributor may approve a change at Tier 2 or above.
- **Individual lookup (REG-019, REG-045).** Individual lookups return only validity and status. Only business and VAT lookups return dated replies, applicable cessation dates and signed consultation proofs.
- **Study leave (REG-040).** Count back the configured number of days from the exact expiry date. The Republic of Example warns 30 days before expiry. Month 35 of 36 illustrates this rule and never triggers a separate warning.
- **Digital VAT clock (REG-006, REG-025).** Only active processing counts towards the 48 hours. Pause while waiting for applicant evidence or legal advice and resume once all requested material arrives. Record active time and time on hold separately.

## R1 to R14 coverage

| Build item | PRD requirements |
| --- | --- |
| R1 foundation | infrastructure for all |
| R2 country pack | core and pack separation (sections 1.4, 7.1), partly. Finish with E0a, E0b, E12a, E13a, E13q to E13y |
| R3 parties and self-service | REG-003, REG-015 (part). Finish with E12a, E13a, E7a, E14e to E14h, E14z |
| R4 permanent TIN | REG-001, REG-002 |
| R5 duplicate prevention | REG-010, feeds REG-024 |
| R6 registration decisions | REG-017 (maker-checker part), REG-024, REG-025 (part). Finish with E12c, E12d, E13b to E13f, E14n |
| R7 tax-type registration | REG-012, REG-027 |
| R8 segmentation | REG-013 |
| R9 lifecycle | REG-038 to REG-045 (states and dormancy) |
| R10 light traders | REG-006 (part). Finish with E13j, E13k, E13v, E14z |
| R11 third-party validation | REG-004, REG-009 |
| R12 joint risk and customs | REG-018, REG-050 (part). Finish with E14a to E14d, E14v to E14y |
| R13 audit and access | REG-017, REG-020 (part). Finish with E2k, E2l, E14l to E14q |
| R14 public contract and proof | REG-019, OpenAPI contract (section 8.1, part). Finish with E14e to E14k and the API contract for each new route |
| Second source study (registry) | Finish with E1f to E1i, E12f to E12n, E15a to E15j |

## Extended backlog

Each item is one 30 to 45 minute pull request that keeps main green, including build, tests, lint and the SonarQube quality gate.
Keep coverage at or above 85% per package and 90% for new packages. Migrations are append-only.
Use the Republic of Example pack, synthetic evidence and local adapters. For work in another module, test the registry's message and its receipt by a simulated consumer.
The crew picks the first eligible item by epic number, then file order. The E12 add-ons are grouped here with the early work and are eligible after R14b even if E0 to E11 are blocked.

### Epic E0 · Rule engine

### E0a · Compile pack guards at startup | REG-028, REG-034 | Depends on R14b

Add cel-go as the only new dependency. go.mod may change along with go.sum. Define named boolean CEL expressions over declared inputs in the JSON pack. Type-check them at load time and include their source and input schema in the pack checksum. Outside scope are evaluation and policy editing.

- Given a guard that compares a boolean to 1 or uses an undeclared field, when the service starts, then startup fails naming the guard.
- Given 2 valid packs differing only in a guard expression, when loaded, then both compile and their checksums differ.

### E0b · Evaluate customs eligibility under a cost limit | REG-012, REG-027 | Depends on E0a

Run guards without I/O under a per-evaluation cost limit. Move the customs requirement for economic activity and import or export intent into the pack. Preserve the existing decision reasons, rule id and edition. Outside scope are moving thresholds into CEL and changing trading permissions.

- Given an economically active applicant with neither intent, when eligibility is checked before and after setting export intent, then the first check refuses customs and the second allows a request.
- Given a guard costing more than a test budget of 10 units, when a type request runs it, then evaluation stops, the refusal is recorded and no request is saved.

### E0c · Share exact money arithmetic | REG-012, REG-044 | Depends on R7a, E4c

Use the [shared money type](../docs/adr/0003-shared-core.md) for VAT threshold and clearance tolerance comparisons. Support checked signed addition, subtraction and exact multiplication with one final rounding step. Keep unsigned inputs unsigned. Outside scope are currency conversion and posting.

- Given a two-place pack, when 0.30 minus 0.10 is compared with 0.20, then they are equal, and rounding calculated values of 1.005 and -1.005 gives 1.01 and -1.01.
- Given excess input precision, a negative turnover, mixed currencies or an out-of-range result, when evaluated, then each fails without a decision.

### E0d · Resolve dated pack thresholds | REG-012 | Depends on E0c, E13q

Add a shared dated table lookup to the checksummed pack. Use it for the VAT voluntary and direct thresholds on the eligibility evaluation day. Treat an existing undated pair as one row covering its edition. Outside scope are tax rates and changing the thresholds.

- Given adjacent rows meeting on 1 July, when evaluating 30 June and 1 July, then each selects only its own row, even during a later replay.
- Given duplicate row IDs, overlapping rows or a gap in required coverage, when loading the pack, then validation fails. A lookup outside coverage returns missing policy.

### E0e · Preserve the basis of a type decision | REG-012, REG-020 | Depends on E0d, R7c

Retain immutable pack editions and link each VAT eligibility decision to its input revision, evaluation day, rule, row and edition checksum. Keep approval rechecks separate from replay. Outside scope is live policy editing.

- Given a submitted choice and a later threshold change, when approval rechecks eligibility, then the new decision records its own basis and the submission still replays under its original row.
- Given a missing archived edition or a mismatched checksum, when replay is requested, then the result is unavailable and no current rule is substituted.

### E0f · Share approval schedules and quorum checks | REG-017 | Depends on R3a, E0c

Build one pure [approval evaluator](../docs/adr/0003-shared-core.md) for ordered reviews. Support an explicit chain without an amount and pack schedules with amount bands, a role and minimum distinct approvers per level. Exercise bands with synthetic fixtures only. Outside scope are new approval powers.

- Given a band starting at 100 requiring 1 supervisor then 2 checkers, when the amount is exactly 100, then a checker cannot go first, the supervisor cannot sign twice and only the second distinct checker completes review.
- Given an unknown role, absent maker, contributor vote or ambiguous band, when evaluated, then approval is refused.

### E0g · Use the shared evaluator for frequency exceptions | REG-017, REG-028 | Depends on E0f, E10d

Pin the non-monetary chain to the submitted revision. Use the shared evaluator for recommendation and decision. Keep the frequency state machine, scope checks and storage constraints in Registry. Outside scope are cadence changes.

- Given a proposer or recommending supervisor with the final role, when either tries to decide, then the change stays pending a distinct approver.
- Given a changed pack after submission, when 2 authorised final approvers race, then the pinned chain governs and exactly 1 decision commits.

### Epic E12 · Bring the early build up to v1.2

### E12a · Validate taxpayer subtypes | REG-003 | Depends on R14b

Extend the two party kinds with pack subtypes for resident and non-resident individuals, sole proprietors, companies, close corporations, cooperatives, state enterprises, partnerships, trusts, estates, public and exempt bodies, diplomats, missions, international organisations and VAT or corporate groups. Map legal forms to ISO 20275 codes and apply subtype requirements at submission. Preserve existing profiles and reuse any fields already added by earlier items. Outside scope are new party kinds and exemption decisions.

- Given a trust draft without a trustee or beneficiary, when submitted, then both missing roles are identified and no company number is requested.
- Given a private or public company missing its registration number and financial year end, when both are supplied and validated, then the saved subtype and its configured legal form code survive a fresh read.

### E12b · Screen additional exact duplicate keys | REG-010 | Depends on R14b

Reuse the issuer and company number check. Capture optional Legal Entity Identifiers (LEIs) and screen normalised bank references and LEIs across offices at submission and final review. Hold new matches for independent review without exposing candidates to applicants. Outside scope are changing the existing identity reservations and treating a shared account as proof of identity.

- Given 2 companies with the same registration number and issuer but different names, when they race to submit, then only 1 can reserve the key.
- Given a new application matching only a dormant party's LEI or an active party's bank reference, when submitted, then each match puts the application in Held and blocks TIN issue.
- Given a bank match first found during approval, when the checker tries to complete the application, then it returns to Held and the applicant sees no other party's details.

### E12c · Score and review possible name matches | REG-010, REG-024 | Depends on R14b

Replace the single-edit rule with a deterministic similarity score for personal, registered and trading names. Record field scores and corroborating facts by revision. Validate ordered advisory and blocking thresholds in the pack and show matching fields side by side only to scoped reviewers. Outside scope are automatic rejection and changes to exact keys.

- Given advisory and block thresholds of 80 and 95, when a name scores 95, then the application enters Held and cannot complete without clearance.
- Given the same thresholds, when scores of 79 and 90 are reviewed, then only the 90 appears as an advisory comparison with field scores and neither score alone blocks approval.
- Given 1 remaining match and no other holds, when an independent reviewer clears it with a reason, then the application returns to Submitted with the reviewer and justification in history.

### E12d · Route applications for clarification | REG-024, REG-025 | Depends on R14b

Let an independent duplicate reviewer send a case back for evidence through the existing correction path. Let a supervisor instead refer legal questions to a legal officer, pausing the processing clock until a written opinion and evidence are attached. For digital VAT, pause for either request and resume when all requested evidence and advice arrive. Record active time and time on hold separately. Outside scope are automatic approval and clearing unrelated holds.

- Given 2 possible matches on revision 3, when the reviewer sends it back with a reason, then the owner sees the evidence request and resubmitting revision 4 reruns both comparisons.
- Given 2 hours of processing, when a supervisor refers a question for 3 hours, then the legal queue shows the case and the clocks show 2 hours processing and 3 hours on hold.
- Given a legal hold and a duplicate hold, when the officer returns an opinion, then the supervisor is notified, the opinion remains in the audit history and only the legal hold clears.

### E12e · Link a separate customs trader identifier | REG-002 | Depends on R14b

Keep the permanent TIN as the default Trader ID. When the pack enables separate customs codes, enforce a one-to-one active link in both directions and return both identifiers on authorised customs enquiries. Outside scope are changing temporary passes and granting customs eligibility.

- Given 1 taxpayer with income tax and customs active under the default pack, when customs enquires, then the Trader ID is the same TIN used for income tax.
- Given a permitted link from TIN A to code C1, when another TIN claims C1 or A claims C2, then both attempts fail and the authorised reply still shows A and C1.

### E12f · Tighten personal name and age checks | REG-003 | Depends on E12a

Refuse digits in given and family names. Add pack bounds on age at the submission date:
- a minimum age that refuses submission unless the subtype allows minors;
- a maximum plausible age, reported as a non-blocking warning.

Outside scope are guardians and name transliteration.

- Given a given name containing a digit, when validated, then the field is refused.
- Given a Republic of Example minimum age of 16 and an applicant aged 15 under the resident individual subtype, when submitted, then submission is refused naming the birth date.
- Given an applicant aged 121, when validated, then a warning is returned and the draft can still be saved.

### E12g · Capture marital status and a spouse link | REG-003 | Depends on E12f

Add an optional marital status to individual profiles, from a pack list. When the pack marks a status as requiring a spouse, require a spouse name. Accept an optional spouse TIN, which must pass the TIN check and belong to an existing individual, without disclosing that individual's details. Outside scope are joint assessment and spouse consent.

- Given a married applicant without a spouse name, when submitted, then the spouse name is identified as missing.
- Given a spouse TIN valid in form but not issued, when validated, then the field is refused with a safe reason and no other party is revealed.

### E12h · Accept secondary activity sectors | REG-003 | Depends on E12a

Allow an ordered list of secondary sectors beside the primary sector. Each must be enabled in the pack, appear once and differ from the primary. Segmentation and tax-choice rules stay on the primary sector unless a pack rule names secondary sectors. Outside scope are activity start dates and sector licences.

- Given secondaries 6201 and 6201, when validated, then the repeated code is refused.
- Given a secondary equal to the primary, when validated, then it is refused and the saved profile keeps the earlier revision.

### E12i · Apply a pack contact policy and flag shared contacts | REG-003, REG-010 | Depends on E12a, E12b

Let the pack require email, phone, either, or both. Normalise email (trimmed and case-folded) and phone (one international form), and store blind indexes beside the sealed values. At submission and at final review, compare them against active, dormant and pending parties across offices. A pack uniqueness mode per contact kind sets the outcome:
- off;
- advisory review signal (the default);
- blocking hold until an independent checker records the parties as distinct.

Never reveal the other holder to the applicant. Add a scoped report listing contact values held by more than one party. Outside scope are contact verification codes and changing exact identity reservations.

- Given the pack requiring both email and phone, when an applicant supplies only email, then the phone is identified as missing.
- Given an active party with `a.citizen@example.org`, when a new application uses `A.Citizen@Example.org`, then it is held with one advisory contact candidate and the applicant sees only a generic reason.
- Given 3 parties sharing one phone, when a scoped officer runs the contact report, then 1 row lists the 3 parties and no out-of-scope party is named.

### E12j · Limit open applications and create attempts | REG-015 | Depends on R14b

Allow each self-service owner only one open full registration application (draft, submitted, held or returned) at a time, enforced under concurrency. Add a pack limit on application creates per owner per window. It is enforced durably and before any draft is saved, and returns 429 with a retry time. Assisted officers are exempt from both limits. Outside scope are anonymous traffic limits and amendment applications.

- Given an owner with 1 returned application, when they open another full application, then the request is refused as a conflict naming the open reference.
- Given a Republic of Example limit of 5 creates per hour, when a sixth create arrives within the hour, then it returns 429 with a retry time and no draft is stored, also after a service restart.

### E12k · Keep draft routing and applicant guidance current | REG-015, REG-023 | Depends on E12l

Re-derive the owning office when a revision changes the physical address of a self-service draft. Give each application a capture due date from a pack number of days. Return next-step guidance for each state in the applicant's own view: what to do next and which channels to use. Outside scope are notifications and changing the office after submission.

- Given a self-service draft whose physical district changes, when revised, then the next read shows the newly routed office and history records the change.
- Given an assisted draft opened on 2 March with a pack capture limit of 3 days, when read, then the due date is 5 March.
- Given a returned application, when the owner reads it, then the guidance names the correction step and channels, without internal flags.

### E12l · Route applications by district and segment rules | REG-013, REG-017 | Depends on E12a

Replace fixed region routing with a priority-ordered pack routing table matched on region, district code, party kind and declared size. A blank field matches any value, and a default office applies when nothing matches. A declared large taxpayer always routes to the large-taxpayer office. An assisted channel may name an office, which must exist in the pack. Record the matched rule id and the office in submission history, and keep the submission office separate from the deciding office. Outside scope are transfers after completion and segment recalculation.

- Given a rule for district D2 at priority 10 and a default rule at 1000, when a party with a D2 address submits, then it routes to D2's office and history names rule 10.
- Given a declared large company in D2, when submitted, then it routes to the large-taxpayer office.
- Given an assisted capture naming an unknown office, when submitted, then it fails validation on the office field.

### E12m · Claim and reassign review work | REG-017, REG-024 | Depends on E12d

Let a checker claim an unclaimed application in their office queue. A second claim conflicts, and only the claimant may decide while the claim stands. A supervisor in the same office may release a claim, or reassign it to another checker with a reason. Reassignment to a contributor is refused. Claims and reassignments go to history. The queue shows the claimant and counts by state. Outside scope are cross-office reassignment and workload balancing.

- Given one claimed application, when another checker tries to decide it, then the decision is refused and the claim remains.
- Given a reassignment to the application's maker, when submitted by the supervisor, then it is refused as a contributor action.

### E12n · Escalate overdue registration reviews | REG-017, REG-049 | Depends on E1c, E12d

Add pack review deadlines in business days for each stage: review, correction and legal opinion. Deadlines use the pack weekday and holiday calendar and count only active processing time. A daily job finds applications past their stage deadline and emits one escalation per breach to the office supervisor, through the E1c task path. A breach in review also lists the application in the supervisor's overdue view. Outside scope are automatic decisions and deadlines for other modules.

- Given a 5-business-day review deadline and a submission on a Friday before a pack holiday Monday, when the job runs, then the due date skips both weekend days and the holiday.
- Given one overdue application, when the daily job runs twice, then the supervisor receives exactly one escalation.
- Given 3 days paused for legal advice, when the job runs, then those days do not count.

### Epic E1 · Lifecycle events and outbox

### E1a · Save lifecycle events with each transition | REG-014, REG-049 | Depends on R14b

Append a versioned CloudEvents 1.0 record to a PostgreSQL outbox in the transaction that writes transition history. Give each event a stable id, subject and sequence so separate steps in one revision remain distinct. Outside scope are delivery and changing allowed transitions.

- Given a clear submission, when approval and completion commit together, then 2 ordered events share the submitted revision and have different ids.
- Given an illegal jump from Draft to Completed or a failed commit, when the operation ends, then neither the state nor the outbox changes.

### E1b · Deliver events in order across retries | REG-049 | Depends on E1a

Deliver committed events at least once in subject order per destination. Retain acknowledgements, retry deadlines and a dead-letter record after exhaustion. Deduplicate at the local receiver by event id. Outside scope are external brokers and replacing joint risk delivery.

- Given 2 queued changes during an outage, when delivery resumes after restart, then the receiver applies change 1 before change 2.
- Given a lost acknowledgement for change 1, when the same event is retried, then the receiver acknowledges its id again but applies the change once.
- Given a limit of 3 failed attempts, when the third fails, then the event remains visible for recovery and later changes cannot overtake it.

### E1c · Route and escalate cross-module tasks | REG-049 | Depends on E1b

Queue a task notice with its case, destination, action, idempotency key and pack deadline. Track acknowledgement and escalate overdue work through the outbox. Outside scope are deciding clearance and processing payments.

- Given a clearance case requiring a refund, when the case commits twice under the same retry key, then Accounting receives 1 logical refund task linked to that case.
- Given a 2-day deadline and 2 tasks, when the daily job runs twice at the deadline, then only the unacknowledged task escalates and it escalates once.

### E1d · Deliver clearance tasks through the outbox | REG-049 | Depends on E1c, E1b

Append a versioned task event in the notice transaction. Route by destination to local Filing, Accounting, Refunds, Audit and Enforcement consumers. Retry until acknowledged, recovering exhausted deliveries from the dead-letter queue with the same key and preserving order. Outside scope are external brokers and ledger entries.

- Given 1 credit refund task for Accounting, when the commit rolls back, then no task or refund event survives.
- Given 1 committed refund task, when Accounting loses its first acknowledgement and delivery resumes, then it applies the task once and acknowledges the same key.

### E1e · Route events by subscription | REG-014, REG-049 | Depends on E1b

Replace the single catch-all local receiver with a destination registry and explicit event subscriptions. Filter payloads by grant and keep retry order and acknowledgements independent per destination. Outside scope are external brokers and changes to source decisions.

- Given 2 subscribers to 1 committed transition, when one is offline, then the other acknowledges immediately and the first receives the same event on recovery.
- Given 1 unsubscribed recipient, when a taxpayer status change commits, then it receives no payload or delivery record.

### E1f · Render pack notice templates for owners | REG-049, REG-021 | Depends on E1e, E2i

Add a notice destination that subscribes to owner notice events and renders a pack template. The template is chosen by family, channel, language and effective date, and the highest version wins. Substitute named fields and refuse a template with an unknown field when the pack loads. Mask personal identifiers unless the family allows them. Resolve the recipient from the owner's correspondence preference, using the postal address before the physical address for letters and never inventing an address. Record one notice per event, family and channel. Outside scope are sending through real providers and changing lifecycle decisions.

- Given a completion event and a Republic of Example template for email and letter, when delivered twice, then exactly 1 email notice and 1 letter notice exist with the TIN and a masked phone.
- Given an owner with no email and no postal or physical address, when a rejection event arrives, then the notice is recorded as unsendable with the reason and no channel is invented.
- Given a template version effective from 1 July, when an event dated 30 June is rendered, then the earlier version is used.

### E1g · Track notice delivery with bounded retries | REG-049 | Depends on E1f

Send rendered email and SMS notices through a simulated channel adapter. Keep each notice's state as pending, sent, delivered, failed or unsendable. Count attempts and retry failures with backoff inside a pack window and limit. Accept delivery and failure callbacks once. Let an operator retry only notices that are still retryable. Portal inbox notices stay delivered on commit. Outside scope are real providers and marketing messages.

- Given a channel outage and a pack limit of 3 attempts in 72 hours, when the third attempt fails, then the notice stays failed, is visible to operators and is not retried again.
- Given an unsendable notice, when an operator asks for a retry, then the request is refused and the notice is unchanged.
- Given a delivered callback received twice, when processed, then the notice is delivered once and history has 1 entry.

### E1h · Queue postal letters for office printing | REG-049, REG-021 | Depends on E1f, R13a

Store each rendered letter as an accessible PDF with escaped content and the pack issuer footer, in a print queue scoped to the owner's office. Refuse a letter without a resolvable address. Let officers in scope list and download letters, and mark them printed with a batch reference. Marking is idempotent and records the actor in history. Outside scope are printer hardware and postage.

- Given 2 letters in office A and 1 in office B, when an office A officer lists the queue, then 2 letters appear and reading the office B letter is refused.
- Given a printed letter, when it is marked printed again, then the batch reference is unchanged and history records 1 print.

### E1i · Expose delivery status and dead-letter recovery | REG-049 | Depends on E1e, R13a

Add authorised reads of deliveries per destination and subject, with their attempts and unresolved dead letters. Add a per-application roll-up status:
- complete when every subscribed destination has acknowledged;
- in progress while retries are pending;
- partial when some destinations acknowledged and others are dead-lettered;
- failed when every destination is dead-lettered.

Add a separately permissioned requeue that keeps the event id, destination and subject order, and record every requeue in history. Outside scope are editing payloads and external brokers.

- Given 1 dead-lettered event and 1 later event for the same subject, when an operator requeues the first, then it is delivered before the second and both keep their ids.
- Given two subscribers where one acknowledged and one is dead-lettered, when the application view is read, then the status is partial and both destinations are listed.
- Given a reader without the recovery permission, when they request a requeue, then access is refused and the dead letter stays unresolved.

### E1j · Claim scheduled escalation work | REG-049 | Depends on E1c, R9b

Give scheduled task escalation a shared [job claim](../docs/adr/0005-peak-load-and-reporting.md) keyed by job, scope and due window. Commit the lease before processing, renew separately and check the current token in each write. Outside scope is replacing the delivery queue.

- Given startup and timer workers racing for one window, when both claim it, then only 1 worker starts and a heartbeat prevents early takeover.
- Given an expired lease, when a new worker claims the run, then the previous worker can neither commit an escalation nor advance progress.

### E1k · Resume bounded escalation batches | REG-049 | Depends on E1j

Page due notices at a fixed cutoff on a capped worker pool. Checkpoint each notice with its escalation event. Isolate failed items, bound retries and expose remaining work. Preserve capacity for requests and urgent delivery.

- Given 3 due notices and a restart after the first commit, when the run resumes, then each notice has exactly 1 escalation event.
- Given the second notice repeatedly fails, when retries run out, then the third still completes and the run reports 1 unresolved item.

### Epic E2 · Profile maintenance

### E2a · Reserve one open maintenance request | REG-032 | Depends on E1a

Reserve the taxpayer on submission of an approval-gated amendment. Allow competing drafts, check the base revision and release the reservation in the transaction that closes the request. Outside scope are locking drafts and preventing unrelated taxpayers from applying.

- Given 2 drafts against revision 4, when both submit concurrently, then 1 succeeds and the authorised loser receives a 409 referencing the open request.
- Given an open request, when it is approved, rejected or withdrawn, then a new request against the current revision can submit immediately.

### E2b · Show reviewers the proposed field changes | REG-033 | Depends on E2a

Save protected before and after values by field path and proposed revision. Return the differences with evidence references to scoped checkers and link approved differences to the resulting profile history. Outside scope are staff screens and copying protected values into logs.

- Given a profile with 3 changes among 60 fields, when a checker opens the request, then the review contains exactly 3 pairs of values and the linked evidence.
- Given approval from revision 4 to 5, when revision 6 later replaces the address, then an auditor can still read the unchanged differences for revision 5.

### E2c · Guard changes of legal form | REG-034 | Depends on E2b, E0b

Apply the pack transition matrix and eligibility guards at submission and approval. Test prohibited forms with pack fixtures and reject changes that invalidate open or current tax types. Outside scope are automatic closure and changing the party kind.

- Given a trust and a prohibited move to a private company, when an officer proposes the move, then the legal form error identifies the blocked transition and the trust remains unchanged.
- Given an allowed change that would invalidate 1 active type, when submitted before and after that type closes, then only the second attempt passes this guard.

### E2d · Verify replacement identity documents | REG-035 | Depends on E2b

Accept changes to verified document keys only for authenticated statutory events with evidence. Rerun duplicate and identity checks, swapping the active key only on independent approval. Outside scope are ordinary edits to identifiers and issuing another TIN.

- Given an active individual, when an officer changes 1 digit of the verified card without a correction event, then the request fails and the original card stays current.
- Given a documented citizenship change from passport to card, when the new key clears screening and review, then the card becomes current and the archived passport remains searchable for duplicates.

### E2e · Route amendments by verification tier | REG-021 | Depends on E2b, E1c

Use the highest pack tier among changed fields. Allow verified low-risk self-service changes, require a registry check or review for medium risk, and require step-up authentication, evidence and independent approval for high risk. Outside scope are live authentication and paying refunds.

- Given a Tier 1 phone change, when the owner verifies the one-time code, then the change commits without a review queue and alerts go to both old and new contacts.
- Given a Tier 2 address change with an inconclusive check, when submitted, then the old address remains effective pending review.
- Given a phone and Tier 3 bank change together, when submitted with step-up proof and evidence, then pending refunds are flagged for hold and neither change takes effect before bank verification and approval.

### E2f · Check walk-in authority and shared accounts | REG-036 | Depends on E2e

Require representative identity and power of attorney evidence for walk-in submissions. Keep bank fields locked without explicit digital authority. Flag shared bank references, require a confirmation letter and queue a risk signal. Outside scope are granting mandates and exposing another account holder.

- Given a walk-in representative with 2 valid proofs but no digital bank authority, when they propose a bank edit, then the change is refused and the account stays unchanged.
- Given a bank reference active on another TIN, when the owner proposes using it, then the request is marked shared, emits 1 risk signal and cannot clear without bank confirmation.

### E2g · Queue follow-up work for approved edits | REG-037 | Depends on E2e

Allow a reviewed financial year end on company profiles. Use approved differences to queue year-end changes, strategic sector transfers and certificate replacements in the approval transaction. Use pack rules to identify affected fields and sectors. Outside scope are changing filing periods, moving offices and signing certificates.

- Given a year end moving from 28 February to 31 December, when approval commits, then Filing receives 1 year-end change with both dates for the transitional period.
- Given a move into a designated large-taxpayer sector and a new printed address, when approval is replayed, then exactly 1 transfer request and 1 certificate replacement request exist.
- Given the same 2 edits, when the amendment is rejected, then neither request exists.

### E2h · Permit verified emergency contact changes | REG-021, REG-032 | Depends on E2e

Add pack-controlled emergency phone and email updates during open work. Require the existing OTP and both alerts, preserve the reservation and prevent a stale decision overwriting a later contact. Outside scope are emergency changes to bank details.

- Given 1 pending address request and emergency contact changes enabled, when the owner verifies a Tier 1 phone update, then both numbers receive alerts and the pending request keeps its lock.
- Given the same open request with the option disabled, when an email change is submitted, then it conflicts with the active request ID and sends no alerts.

### E2i · Apply the full contact and identity tiers | REG-021 | Depends on E2e, E2g

Support correspondence and postal preferences with immediate out-of-band confirmation. Allow documented legal name changes and classify them and financial year end changes as Tier 3 in the example pack. Require step-up authentication, evidence and independent approval for every Tier 3 change, even after a definitive match. Contributors cannot approve. Keep the printed-field rules. Outside scope are changes to identity numbers.

- Given a verified Tier 1 postal preference change, when committed, then the owner gets 1 immediate confirmation without a review task.
- Given a legal name change or a year end moving from 28 February to 31 December, when submitted without step-up or proof, then neither can take effect and a complete request still needs an independent checker.

### E2j · Deliver year end changes to Filing | REG-037 | Depends on E2g, E1b

Bridge approved year end requests to the ordered outbox with the old and new dates and taxpayer revision. Prove the local Filing consumer receives the transitional period instruction. Outside scope are assessment and tax calculation.

- Given a change from 28 February to 31 December, when approved and replayed, then Filing receives 1 instruction with both dates for the stub period.
- Given the same change, when approval rolls back, then Filing receives 0 instructions.

### E2k · Record effective profile intervals | REG-020 | Depends on E2i, E2b

Index approved profile revisions and their protected field changes by effective date and recording time. Cover legal name, address, bank, year end and all other profile attributes. Append corrections without rewriting earlier knowledge. Outside scope are deleting superseded facts and exposing protected values in audit logs.

- Given 2 name and address changes in 5 years, when the profile is reconstructed on 2024-06-30, then the version effective on that date supplies both fields.
- Given 1 year end correction effective on 2024-06-30 but recorded later, when the recording cutoff precedes that correction, then the earlier year end remains visible.

### E2l · Record mutation context centrally | REG-020 | Depends on E2b, E1a

Extend the common audit writer to bind actor, role, channel, IP or device fingerprint, timestamp and reason to each protected before and after pair or version reference. Preserve service identities and transaction rollback. Outside scope are logging raw protected values and collecting unrelated device information.

- Given 1 approved change of 3 fields, when audited, then the actor context and reason resolve to exactly those 3 before and after pairs.
- Given 1 failed commit, when the history is reread, then 0 records claim that the change took effect.

### E2m · Clear Tier 2 changes by match or independent review | REG-021, REG-017 | Depends on E2e

Apply a Tier 2 address or activity change on a definitive automated match. Route failed and inconclusive checks to an independent reviewer with documentary evidence. Keep the highest changed tier in control. Outside scope are changes to Tier 1 and Tier 3 requirements.

- Given a Tier 2 address change, when the automated check returns a definitive match, then the new address takes effect without human approval.
- Given a failed or inconclusive Tier 2 check, when a contributor tries to approve or a reviewer lacks documentary evidence, then approval fails and the old value remains effective.
- Given the same pending change, when an independent reviewer approves it with documentary evidence, then it takes effect without a successful repeat check.

### E2n · Refuse empty amendments and notify decisions | REG-033, REG-021 | Depends on E2b, E2e

Refuse a profile amendment at submission when the proposed revision differs from its base in no field. The refusal names the request and leaves no reservation behind. Queue one owner notice event when a Tier 2 or Tier 3 amendment is approved, returned or rejected. The notice carries the request reference and the decision, never the protected values. Keep the Tier 1 alerts to the old and new contacts. Outside scope are letter templates and new delivery channels.

- Given an amendment whose proposed profile equals revision 4, when the owner submits it, then the request is refused as unchanged and no reservation exists.
- Given a Tier 3 legal name change, when an independent checker approves it, then exactly 1 decision notice is queued with the request reference and no name values.

### E2o · Bound year end changes by pack period limits | REG-037 | Depends on E2j

At submission and at approval, compute the transitional period between the old and new financial year end. Refuse it when it exceeds the pack's maximum in months. Return non-blocking warnings in three cases:
- the period is shorter or longer than twelve months;
- the taxpayer holds no active income tax type;
- open income tax periods will be replaced.

Record the computed period on the Filing instruction. Outside scope are stub returns and recalculating assessments.

- Given a Republic of Example maximum of 18 months, when a company's change gives a 19-month transitional period, then the amendment is refused and the old year end stays effective.
- Given a move from 28 February to 31 December, when submitted, then the response warns of a 10-month short period and approval sends Filing 1 instruction carrying both dates and the length.

### E2p · Keep a verified refund account on bank removal | REG-021, REG-036 | Depends on E2f

Refuse an amendment that clears the bank reference while the taxpayer holds an active type that can receive refunds. The amendment is allowed only if it also supplies a replacement that passes bank verification. Keep the prior reference readable in effective history. Preserve the Tier 3 step-up, evidence and refund-hold rules. Outside scope are paying refunds and closing bank accounts.

- Given an active VAT registration and a verified bank reference, when an amendment removes the reference without a replacement, then it is refused and the old reference stays effective.
- Given a replacement that passes verification and independent approval, when committed, then the new reference takes effect and the old one remains in history.

### Epic E3 · Suspension and reactivation

### E3a · Monitor returns due before suspension | REG-038 | Depends on E2a, E1c

Extend the single-type suspension request to obtain the list of returns through the proposed date from a Filing simulation. Reserve the target, show outstanding periods and run pack reminder and cancellation timers. Outside scope are filing returns and final suspension.

- Given 2 outstanding returns on submission, when the request is acknowledged, then the owner sees both periods and a reminder is scheduled for day 7.
- Given 1 return still missing, when daily runs repeat on days 7 and 15, then 1 reminder and 1 cancellation notice are sent, the request closes and the type remains Active.

### E3b · Clear and suspend one tax type | REG-039 | Depends on E3a

Open a pending suspension case on supervisor approval. Lock conflicting maintenance and transfers while allowing corrections and payments. Check open cases, unposted returns and balances through local adapters. Route credits for refund and debits for collection. Require a separate final check before suspension. Outside scope are ledger writes and parent suspension.

- Given 1 unposted return, when it remains unprocessed beyond 2 business days, then the processing manager receives an escalation and final approval stays blocked.
- Given an unpaid debit of 100, when 30 days pass after the payment notice, then Enforcement receives 1 task and the type stays pending.
- Given all 3 checks clear, when an independent checker approves, then only the target becomes Suspended, the owner is notified and Filing receives a pause instruction.

### E3c · Track suspension expiry | REG-040 | Depends on E3b

Validate reason-specific end dates and evidence for extensions. Warn the owner and case officer before expiry and flag unresolved suspensions for review under the example pack. Outside scope are automatic reactivation and deregistration decisions.

- Given a study leave limit of 36 months, when a 37-month request is submitted, then the end date is refused.
- Given 30 days left on approved leave, when the daily job runs twice, then the owner receives 1 warning and the officer receives 1 review task.
- Given no extension or closure by expiry, when the job runs, then the type remains Suspended and is flagged for review.

### E3d · Reinstate a verified tax type | REG-041 | Depends on E3b

Handle owner and officer requests through the existing reactivation decision. Recheck parent, eligibility, address and bank evidence. Record the effective date and queue filing resumption and certificate replacement together. Outside scope are reopening old periods and issuing credentials.

- Given suspended VAT and stale bank evidence, when approval is attempted, then VAT remains Suspended and no resumption event is written.
- Given current evidence and an active parent, when independent approval takes effect on 1 July and is replayed, then VAT is Active and the outbox holds 1 resumption dated 1 July and 1 certificate request.

### E3e · Let owners request suspension and prepare returns | REG-038 | Depends on E3a

Allow the owner to request a dated temporary halt. Ask simulated Filing to prepare any missing pre-populated returns through that date before listing prerequisites. Reuse the day 7 and day 15 monitor. Outside scope are filing returns on the owner's behalf.

- Given 2 unfiled periods through the proposed date including 1 missing return, when the owner submits, then Filing prepares the missing return once and the acknowledgement lists both with a day 7 reminder.
- Given 1 later period and 1 prerequisite still unfiled on day 15, when the daily job runs, then only the prerequisite causes cancellation and the owner receives 1 notice.

### E3f · Require clearance on every suspension route | REG-039, REG-017, REG-032, REG-014 | Depends on E3e, E3b

Route approval of a ready request into one pending case. Keep the earlier status tests green by exercising the same final states through clearance. Block every direct suspension shortcut, including aliases, and expose scoped case checks and independent final decisions through the API. Keep revised returns and payments available. Outside scope are ledger mutations.

- Given 1 unfiled prerequisite, when the supervisor approves through either status route, then no suspension occurs and the request waits.
- Given all prerequisites filed, when the supervisor initiates clearance, then 1 pending case locks that account and only a different authorised checker can suspend it after all 3 gates pass.

### E3g · Run suspension escalations each day | REG-039, REG-049 | Depends on E3f, E1d

Recheck pending Audit and Enforcement cases, returns and balances on the daily run. Notify the return officer on first unposted return, the manager after 2 business days and the owner on debit. Reuse the existing refund and day 30 enforcement tasks with durable delivery. Outside scope are posting returns and collecting money.

- Given 1 unposted return, when 2 business days pass and the next daily run repeats, then the officer has 1 task and the processing manager has 1 escalation.
- Given 1 unpaid debit, when day 30 arrives after the payment notice, then Enforcement receives 1 task and suspension remains blocked.

### E3h · Expose suspension expiry review | REG-040 | Depends on E3f, E3c

Expose the officer queue and evidenced extensions for approved cases. Carry the reason and end date from the request, and let officers refer cases for reactivation or closure. Count back the configured warning days from the exact expiry date. Outside scope are unattended approval decisions.

- Given 36 months of study leave expiring on 1 August and a 30-day lead, when the monitor runs on 1 and 2 July, then it sends nothing on 1 July and on 2 July the owner receives 1 reactivation notice and the officer sees 1 case with both referral options.
- Given a 6-month seasonal ceiling, when an officer proposes month 7 or omits fresh evidence, then the extension fails and the existing expiry stands.

### E3i · Deliver dated resumption to Filing | REG-041 | Depends on E3d, E1b

Consume the approved resumption event in a local Filing schedule projection keyed by type and period. Preserve historical periods across replay and reject stale instructions. Outside scope are calculating return amounts.

- Given suspended VAT resuming on 1 July, when approved and delivered twice, then the projection starts in July with 1 entry per due period and no change to June.
- Given 1 existing July entry, when the same effective period arrives after restart, then no second July entry appears.

### E3j · Start an approved suspension on a future date | REG-039, REG-038 | Depends on E3f, E3g

Let the owner or a maker request a suspension start on or after today and carry it into the pending case. When all gates pass and an independent checker approves before that date, hold the case as cleared. The daily run suspends the type on the start date, after rechecking the gates. Never accept a start earlier than the approval day. Outside scope are backdated suspensions and ledger writes.

- Given a request starting on 1 September with all 3 gates passing on 20 August, when the checker approves on 20 August, then the type stays Active until the daily run on 1 September suspends it and Filing receives 1 pause instruction.
- Given a cleared case starting on 1 September and a new open case on 31 August, when the daily run reaches 1 September, then the type stays Active and the case is blocked.

### Epic E4 · Deregistration and archival

### E4a · Verify grounds for deregistration | REG-042 | Depends on E2a, E1c

Verify reasons and dates for taxpayer or single-type closure through local civil or company checks or mandatory documentary evidence. Link executor details on confirmed death. Outside scope are handling estates and deciding clearance.

- Given a company seeking liquidation with no registry confirmation, when captured without a liquidator certificate, then the case identifies the missing proof and cannot proceed.
- Given confirmation of death on 4 May with an executor reference, when verified, then the case retains the event date and executor against the same individual TIN.

### E4b · Request final periods and restore them on withdrawal | REG-043 | Depends on E4a

Lock the target when clearance opens. Queue a Filing instruction to truncate the current period, cancel later periods and generate missing final returns using the pack due interval. Queue restoration on rejection or withdrawal and release the lock. Outside scope are calculating tax and storing returns.

- Given monthly VAT and a case opened on 18 June effective that day, when the case commits with a 10-day interval, then the instruction covers 1 to 18 June, due 28 June, and cancels July onward.
- Given a pending case, when withdrawal is replayed, then Filing receives 1 restoration for that case and the target is available again.

### E4c · Recheck deregistration clearance daily | REG-044 | Depends on E4b, E3b

Reuse suspension checks for open audit, objection or enforcement cases, unfiled or unposted final returns and outstanding balances. Route each failure separately and recheck until all gates pass under pack policy. Outside scope are clearing debt and paying credits.

- Given 1 open audit and a debit of 200 above tolerance, when clearance runs, then closure is blocked, Audit and Collections receive tasks and the owner receives a statement and payment notice.
- Given only a credit of 50, when Accounting confirms the requested refund and the daily job reruns, then the balance gate passes without a second refund task.
- Given 1 filed but unposted final return, when the other gates pass, then the return officer receives a task and closure still waits for posting.

### E4d · Finalise closure and preserve the archive | REG-045 | Depends on E4c

Require officer submission and independent approval against current clearance. Extend terminal history with the effective date, read-only retention and a formal notice. Record immediate credential invalidation and queue the deregistration certificate. Outside scope are physical deletion and reopening terminal TINs.

- Given a pending case with 3 passed gates, when the submitting officer tries to approve it, then the case stays locked and no notice is sent.
- Given independent approval on 18 June, when a taxpayer closes, then the TIN stays reserved, all its credentials are invalid from that date and 1 notice is queued.
- Given a 10-year retention period, when an auditor looks up the TIN after 9 years, then the record shows Deregistered, the effective date and the full read-only history.

### E4e · Verify terminal grounds against trusted evidence | REG-042, REG-045 | Depends on E4d

Check civil and company confirmations against a local adapter instead of accepting caller assertions. Link returned executor details automatically. Require specific documentary proof for unconfirmed death, dissolution, liquidation or permanent emigration and retain a distinct liquidation outcome alongside ordinary closure and death. Outside scope are estate administration and live feeds.

- Given a confirmed death on 4 May, when the civil adapter returns an executor, then the same case links that executor without a second entry by the officer.
- Given 1 liquidation request without confirmation, when a caller supplies only a positive flag, then approval waits for a liquidator certificate and a verified liquidation can close as Liquidated.
- Given 1 emigration request without authoritative confirmation, when the required documentary proof is missing, then approval fails until the evidence is attached.

### E4f · Route single type closures through clearance | REG-042, REG-043, REG-044, REG-045, REG-014 | Depends on E4e, E4b

Open a scoped case for compulsory or voluntary type closure through every status route. Verify the statutory ground including below-threshold cessation, require proof where no register confirms it, and reuse truncation and restoration for just that account. Adapt existing closure journeys to pass clearance and keep direct approval blocked until all gates pass. Outside scope are closing sibling accounts.

- Given VAT cessation below threshold without evidence, when a checker attempts closure, then VAT stays open and the case lists the missing proof.
- Given 2 active types with verified VAT cessation on 18 June, when the case opens and is withdrawn, then Filing gets 1 truncation and 1 restoration for VAT alone.

### E4g · Finalise a cleared tax type independently | REG-017, REG-044, REG-045 | Depends on E4f, E4c, E4d

Run all 3 daily gates for a single type, require officer submission and independent final approval and recheck before commit. Archive only that account read-only for the pack retention period, invalidate its credentials and queue the notice and certificate. Outside scope are deleting history and cancelling the master TIN.

- Given 1 open Audit case and a VAT debit, when a supervisor tries to close VAT, then both tasks issue and the account remains pending.
- Given 3 passed gates on 18 June, when a different supervisor approves, then VAT closes with that date, its credentials become invalid, 1 notice and certificate request issue and its 10-year history remains readable.

### E4h · Correct the final return deadline and intervening periods | REG-043 | Depends on E4f

Base the due date on the case opening day plus the pack calendar interval. Compare the Filing snapshot to the periods through cessation and request every missing intervening return once, including outstanding obligations on suspended types. Outside scope are calculating liabilities.

- Given monthly VAT ending 18 June and a case opened 20 June, when the interval is 10 days, then June covers 1 to 18, is due 30 June and July onward cancels.
- Given a missing May return and an existing final June return, when clearance opens on 18 June, then only May needs generation and its deadline is 28 June.

### E4i · Notify owners and deliver clearance tasks | REG-044, REG-049 | Depends on E4g, E1d

Send the owner a notice for outstanding final returns alongside the officer task. Route actual balance and open-case notices through the transactional task dispatcher, including registry.tpn.refund_clearance to Accounting. Expose scoped refund acknowledgement to the daily recheck. Outside scope are issuing payments.

- Given 1 unfiled final return, when clearance runs twice, then the owner receives 1 notice and the return officer gets 1 linked task.
- Given 1 net credit and no open cases or returns, when Accounting is unavailable and later acknowledges the refund clearance event, then the same key retries and closure waits for confirmed settlement.

### E4j · Let owners request whole-taxpayer closure | REG-042, REG-045 | Depends on E4g, E4i

Let a signed-in owner propose closure of their own taxpayer record, list their closure requests and withdraw one while it is pending. The request uses the same proposal, ground verification and clearance case as an officer proposal and records the owner channel. An officer confirms it before an independent checker decides. The owner sees the blocking gates in plain words, without internal case details. Outside scope are owner approval of any closure and closing another party's record.

- Given an owner of an active individual record with no open work, when they propose closure with a ground and an event date, then 1 pending case opens on the owner channel, the record is reserved and no status changes until an independent checker approves.
- Given an owner with 1 unfiled final return, when they read their request, then it lists that period as blocking and shows no other party's or officer's data.
- Given a pending owner request with a final-period instruction queued, when the owner withdraws it twice, then the reservation is released and Filing receives exactly 1 restoration.

### E4k · Require a verified payout account before closing with a credit | REG-044 | Depends on E4i, E2f

When a closure case covers a type the pack marks as refund-bearing, require at least one current bank account with verified ownership before the case opens. When the balance gate later finds a credit, recheck that a verified account still exists before routing the refund task. Outside scope are paying refunds and changing bank details inside the case.

- Given a VAT closure for a taxpayer with no verified bank account, when proposed, then it is refused naming the missing account and no reservation is taken.
- Given a credit of 50 and the only verified account removed after the case opened, when the daily recheck runs, then the balance gate stays blocked with a payout-account reason and no refund task is sent.
- Given a credit of 50 and a verified account, when the gate runs twice, then exactly 1 refund task is routed.

### E4l · Send back, hold and record administrative closure grounds | REG-042, REG-045 | Depends on E4g

Let an independent checker send a pending closure case back to its maker with a required reason. Let the maker hold a case with a reason while waiting for the applicant. A returned case keeps its reservation and gates, and resubmission re-evaluates clearance. Add two grounds that need no external register:
- duplicate record, which must name the surviving TIN;
- administrative closure, which requires a decision reference.

None of these actions is allowed once the case is final. Outside scope are merging records and reopening a terminal TIN.

- Given a pending case, when a checker sends it back without a reason, then the request is refused and the case is unchanged.
- Given a case on hold, when the daily job runs, then no gate task is re-sent until the hold is lifted.
- Given a duplicate-record ground naming an unknown TIN, when proposed, then it is refused.

### Epic E5 · Transfers

### E5a · Open a verified transfer case | REG-046 | Depends on E2g

Verify a relocation against the pack district or a simulated company record. Accept officer segment changes and consume automatic promotion requests. Reserve the taxpayer and route the proposed destination to the current office for review. Outside scope are changing the home office and approving the transfer.

- Given a taxpayer in office A moving to HOME South, when the district check passes, then A receives a pending transfer to B and remains the home office.
- Given 2 deliveries of the same strategic sector promotion, when processed, then 1 case opens with the configured large-taxpayer office and segment.
- Given an unverified address, when a move is requested, then no case opens and the taxpayer remains unlocked.

### E5b · Clear and hand over the dossier | REG-047 | Depends on E5a, E3b

Block conflicting work during transfer. Check open cases and unposted returns before a supervisor in the sending office can authorise handover. Give the receiving office scoped access to the dossier and its evidence on handover. Outside scope are physical records and final acceptance.

- Given 1 open case or 1 unposted return, when office A tries to approve, then the transfer stays pending and B cannot read the dossier.
- Given both checks clear, when an independent supervisor in A approves, then status becomes Transferred and B sees 1 acceptance task with the evidence references.

### E5c · Accept the transfer at the destination | REG-047 | Depends on E5b

Require explicit receiving-office sign-off to activate the new office and segment. Keep both decisions and the prior assignment in history, release the reservation and request a replacement certificate for a changed address. Outside scope are changing the TIN and reopening past decisions.

- Given a handover from A to B, when a supervisor in A tries to accept it, then the request fails and status stays Transferred.
- Given a changed address, when B accepts twice with the same key, then the taxpayer is Active in B with 1 replacement request and both office decisions in history.

### E5d · Check relocation against district boundaries | REG-046 | Depends on E5a

Add the pack polygon check for taxpayer requests, retain the business register alternative and require a verified destination for authority promotions and demotions. Present the case to the losing supervisor. Outside scope are map rendering and changing district policy.

- Given headquarters moving from A to a point inside district B, when the owner requests transfer, then A's supervisor sees 1 verified request to B.
- Given a point outside B with no confirming register entry, when submitted for B, then no case opens.

### E5e · Track optional paper archive handover | REG-047 | Depends on E5c

Allow a pack to record a physical archive barcode and receipt on the transfer history independently of the digital dossier. Outside scope are shipping services and barcode hardware.

- Given 1 transfer with no paper barcode, when A transmits the dossier, then B can accept immediately and the taxpayer becomes Active.
- Given 1 accepted transfer, when B records the same archive barcode twice, then history shows 1 receipt without changing the office.

### E5f · Share reservations across competing workflows | REG-032, REG-045 | Depends on E5c, E3f, E4g, E2h

Check maintenance, document changes, type edits, suspension, closure and transfer against the same taxpayer and account reservations at submission. Key locks by actual taxpayer and registration, never a shared tax code. Permit independent accounts and configured emergency contacts. Release atomically on every final outcome. Outside scope are locks on unsent drafts.

- Given 1 pending transfer, when another session submits maintenance or suspension, then it receives a conflict with the active ID and cannot acquire a second lock.
- Given 2 independent accounts, when VAT suspension opens, then unrelated payroll work can proceed but a whole-taxpayer change waits until rejection, withdrawal or completion commits.
- Given 2 unrelated VAT holders, when the first requests closure, then the second can still submit a VAT amendment.

### E5g · Apply the verified relocation address on acceptance | REG-046, REG-047 | Depends on E5c, E5d

Store the verified destination address on the relocation case. When the receiving office accepts, write it to the profile as a new effective revision so that the reissued certificate shows the new address. Refuse a relocation whose verified district resolves to the current office, and point the requester to an ordinary address amendment. Require a non-blank reason on every transfer request. Opening a case still never changes the home office. Outside scope are postal address changes and moving open filing periods.

- Given a taxpayer in office A relocating to a point in the South region, when office B accepts, then the profile's physical address is the verified destination, the revision increases by 1 and 1 certificate replacement is queued.
- Given a relocation to an address that still routes to office A, when submitted, then no case opens and the response explains that an address amendment is required.

### E5h · Withdraw or reject a pending transfer | REG-047, REG-032 | Depends on E5c, E5f

Add three terminal outcomes to the transfer case:
- the requester or a scoped maker withdraws a pending case;
- a supervisor in the losing office rejects a pending case;
- a supervisor in the receiving office rejects a transferred case.

Each needs a reason, releases the taxpayer reservation, revokes any receiving-office dossier grant and leaves the home office unchanged. Outside scope are reopening a closed case and physical archive returns.

- Given a pending transfer from A to B, when the owner withdraws it with a reason, then the case is withdrawn and a maintenance amendment can submit immediately.
- Given a transferred case, when a supervisor in B rejects it with a reason, then B can no longer read the dossier and the taxpayer stays in A.
- Given a transferred case, when a supervisor in A tries to reject it as the receiving office, then the request fails and the case stays Transferred.

### E5i · Block handover on overdue unfiled periods | REG-047 | Depends on E5b

Extend transfer clearance with the existing adapter pattern. Block losing-office approval while any registered type has an unfiled obligation past its due date. Return draft returns and a non-zero account balance as handover warnings. Fail closed when a blocking source is unavailable, and list any unavailable warning sources. Outside scope are posting returns and settling balances.

- Given 1 overdue unfiled VAT period, when a supervisor in office A approves the transfer, then it stays pending and the blocker names the period.
- Given 1 draft return and a credit balance but no blockers, when approved, then the status becomes Transferred and both warnings are recorded on the handover.

### Epic E6 · Officer-initiated and migrated records

### E6a · Register a proven liability on an officer's request | REG-026 | Depends on E1c

Extend assisted capture with a compulsory source, evidence and statutory start date. Require independent approval for a new taxpayer or an existing taxpayer's type. Queue the formal notice and send the approved start to Filing. Outside scope are backdating ordinary requests and creating returns.

- Given an unregistered business with evidenced turnover of 600,000 from 1 April, when a supervisor approves compulsory VAT on 1 June, then 1 TIN and VAT registration are linked, Filing receives the 1 April start and the owner receives 1 notice.
- Given an existing taxpayer, when the initiating officer attempts to approve a second type, then no type activates and no notice is sent.

### E6b · Quarantine unverified migrated records | REG-023, REG-011 | Depends on E2a

Quarantine incomplete imports as dormant and unverified outside the active register. Reuse draft capture to save corrections and resume review by reference. Require the usual identity and duplicate checks before release. Outside scope are bulk file parsing and bypassing approval.

- Given 10 migrated records including 2 missing required identity evidence, when screened, then those 2 remain unverified and contribute zero to the active count.
- Given a quarantined record with a partial correction, when another authorised session resumes it, then the same draft reference and changes remain and no second TIN exists.

### E6c · Find unregistered operators in a batch | REG-011 | Depends on E6b

Match synthetic vendor and importer rows against the register. Route invalid historical records to quarantine and rank unmatched registration leads by pack materiality. Outside scope are compulsory decisions and live data feeds.

- Given a threshold of 10,000 and unmatched rows worth 9,999, 12,000 and 30,000, when screened, then 2 leads appear with 30,000 first.
- Given 1 known importer and 1 invalid migrated identity, when the batch is replayed, then neither becomes a new lead and only 1 quarantine record exists.

### E6d · Expand discovery sources | REG-011 | Depends on E6c

Adapt company, mobile money, payment gateway, digital platform, land and vehicle rows to the same active-register linkage and ranked lead rules as vendors and importers. Outside scope are external connections and compulsory decisions.

- Given 1 known company and 1 unmatched platform operator above materiality, when linked, then only the operator becomes a lead.
- Given 1 operator repeated in mobile money, payment, land and vehicle files, when replayed, then the same identity yields 1 prioritised lead.

### E6e · Prove compulsory back periods | REG-026 | Depends on E6a, E3i

Carry the authority source and audit, customs or discovery evidence through approval without a consent prerequisite. Exercise the simulated Filing recipient from the statutory date for both new and existing taxpayers. Outside scope are real return generation and debt assessment.

- Given a business liable from 1 April and approved on 1 June, when Filing receives the order twice, then the first monthly period is April and none precedes April.
- Given 1 existing TIN with audit proof and no consent, when an independent supervisor adds VAT, then the authority source persists and 1 formal notice uses the existing TIN.

### E6f · Warn when importers lack a required type | REG-011, REG-050 | Depends on E6d, E0b

Evaluate each taxpayer's recent synthetic customs declarations within the pack lookback, ignoring rejected and cancelled ones. Raise two kinds of warning:
- a missing-registration warning when imports exist without an active, approved or pending import tax type;
- a review warning when declarations exist without an active-like VAT registration.

Show the warnings at type eligibility and at VAT request time. An unavailable source returns an explicit unavailable result, never "no issues". Outside scope are compulsory cases and live customs feeds.

- Given 2 accepted imports in the last 6 months and no import tax type, when eligibility is evaluated, then 1 missing-registration warning appears, and a rejected declaration alone produces none.
- Given the customs source is down, when readiness is evaluated, then the result is unavailable.

### Epic E7 · Structures and ownership

### E7a · Attach branches and trading names to one TIN | REG-031, REG-003 | Depends on E2e

Extend approved profile revisions with multiple trading names and branches. Preserve the existing trading name and record each branch's address, district, location, activity, contact and optional type reference. Outside scope are issuing branch TINs and calculating payroll.

- Given a company with 25 outlets, when its amendment completes, then 25 distinct branch addresses and activities are readable under 1 TIN.
- Given a sole trader with 1 alias, when a second name is approved, then both names resolve to the same party and the prior revision still has 1 alias.

### E7b · Record parent and group links | REG-031 | Depends on E2b

Record dated head office, parent, subsidiary and VAT group relationships on approved revisions. Retain foreign parent country, identifier and optional LEI without creating a local taxpayer. Outside scope are consolidated filings and ownership calculations.

- Given a subsidiary with a foreign parent, when approved, then 1 parent link retains its country, foreign TIN and 20-character LEI.
- Given 2 members in a VAT group, when one membership ends on 1 May, then both appear on 30 April and only 1 appears on 1 May.

### E7c · Validate direct ownership and control | REG-005 | Depends on E2e

Version ownership, voting shares and control roles for entities and trusts, including directors, partners and trust participants. Record politically exposed person flags and identify natural persons by pack thresholds or effective control. Keep declarations protected and export scoped BODS 0.4 entity, person and relationship statements. Outside scope are tracing indirect shares and publishing personal details.

- Given direct shares of 25% and 24.99% and a 25% threshold, when approved with no other control, then only the first person qualifies and both relationships appear in the authorised export.
- Given 2 direct shares totalling 101%, when submitted, then the total fails validation and no approved ownership version changes.

### E7d · Trace indirect beneficial ownership | REG-005 | Depends on E7b, E7c

Traverse the approved graph as of a requested date for authorised staff. Multiply shares along each path, aggregate distinct paths and stop cycles. Outside scope are public graph queries and inferring missing holdings.

- Given a person holding 60% of a parent that owns 50% of a subsidiary, when queried, then the effective share is 30% with both links shown.
- Given a second direct stake of 5% ending on 1 June, when queried for 31 May and 1 June, then total effective ownership is 35% and 30% respectively.
- Given a link back to a visited company, when traversal reaches it, then the cycle is flagged and no stake is counted twice.

### E7e · Collect ownership at application time | REG-005, REG-021, REG-003 | Depends on E7c

Apply the direct graph checks on entity and trust applications. Distinguish profit, equity, voting and effective control, support directors, partners, shareholders, settlors, trustees, protectors and beneficiaries, and carry PEP flags to protected revisions. Classify director changes as Tier 2 and clear them on a definitive automated match. Route failed or inconclusive checks to independent review with documentary evidence. Classify beneficial ownership edits as Tier 3 and always require independent approval. Outside scope are public disclosures.

Also in scope: apply a pack table per legal form when ownership and control are collected:
- the roles allowed for the form, with trust roles allowed only on trusts;
- the minimum count of each role, for example two partners for a partnership, one owner or one senior managing official for a company, and one trustee and one beneficiary for a trust;
- the statutory officer kinds the form must name.

Require a percentage on share-holding roles. Require an identifier, or a recorded reason for its absence, for every declared person. Refuse ending the last trustee or beneficiary without a replacement. Report every shortfall and every disallowed role at submission.

- Given a trust with a settlor controlling 25% and a protector exercising effective control, when submitted with a beneficiary holding 24.99% without control, then both qualifying people are flagged and the BODS 0.4 statements retain their distinct roles.
- Given direct shares totalling 101%, when captured before issue, then the application identifies the excess and cannot complete.
- Given a Republic of Example partnership declaring 1 partner, when submitted, then the partner count is identified and the application cannot complete.
- Given a trust listing a shareholder, when submitted, then the role is refused for the trust form.
- Given a trust whose only trustee is ended without a replacement, when the amendment is submitted, then it fails and the trustee stays current.
- Given a company without the public officer its legal form requires, when submitted, then the missing officer is reported.

### E7f · Authorise financial intelligence graph queries | REG-005 | Depends on E7d, E7e

Expose effective ownership and BODS 0.4 JSON to the financial intelligence role under a scoped warrant or agreement. Apply the pack threshold to aggregated indirect natural-person stakes and log access. Outside scope are unrestricted graph downloads.

- Given a 60% stake in a parent holding 50% of its subsidiary, when a scoped investigator queries the subsidiary, then the graph reports 30% and flags the person at a 25% threshold.
- Given the same 2 links outside the warrant, when queried, then no relationship is returned and the refusal is recorded.

### E7g · Give branches stable references and a dated lifecycle | REG-031 | Depends on E7a, E2b

Give each branch on an approved revision:
- a stable reference that is unique within its TIN and survives later revisions;
- a name;
- an optional pack establishment category;
- an opening date.

Mark exactly one establishment as the main place of business. Let an amendment close a branch with a reason and a closing date after its opening date. Refuse closing or removing the main establishment until another is marked main. Reopen only a closed branch, with a reason. Outside scope are branch TINs, sub-account numbers and payroll.

- Given a company with 3 branches and 1 main establishment, when an amendment marks a second branch as main, then exactly 1 branch is main on the new revision and the earlier revision still shows the first.
- Given a branch opened on 1 March, when an amendment closes it on 28 February or without a reason, then validation fails.
- Given the main establishment, when an amendment tries to close it, then the request fails until another branch is marked main.

### Epic E8 · Tax agents and mandates

### E8a · Register a verified representative | REG-016 | Depends on R14b

Link a representative role to an active full taxpayer. Validate practitioner, public officer, accounting officer, bookkeeper and trustee requirements using the pack and a simulated practice-number check where required. Outside scope are live professional registers and granting access to clients.

- Given an active practitioner with a matching practice number, when registration is replayed, then 1 agent record exists with access to zero clients.
- Given an accounting officer with a failed practice check, when registration is requested, then no verified role is created.

### E8b · Grant and end scoped mandates | REG-016 | Depends on E8a

Let clients offer and inspect dated mandates by action and tax type. Require agent acceptance, support withdrawal, decline, revocation and renunciation, and enforce expiry at read time and in daily processing. Replace scope by revoking and granting again. Outside scope are staff grants and delegated decisions.

- Given an offer for VAT and PAYE from 1 May, when the agent accepts on 3 May, then authority begins on 3 May and both parties can see its scope.
- Given an exclusive end of 1 July, when checked on 1 July before the daily run, then the mandate has expired and repeated runs record 1 expiry.

### E8c · Enforce authority on each delegated action | REG-016 | Depends on E8b, E2f

Check the named client, agent, status, dates, action and type in the transaction for each delegated read or change. Record the actor, client and mandate and retain the agent as a contributor. Outside scope are delegated bank edits and implementing filing.

- Given a VAT and PAYE viewing mandate, when the agent reads VAT and then tries an income tax edit and a bank edit, then the read succeeds and both edits return 403.
- Given a client revocation committed 1 second before a delegated request, when the agent reuses the same session, then access fails and earlier actions keep their attribution.

### E8d · Validate signed walk-in bank authority | REG-016, REG-036 | Depends on E8c, E2f

Resolve exceptional walk-in bank authority against an active taxpayer-signed high-privilege mandate at capture, submission and approval. Expose read-only field permissions without it. Keep ordinary delegated bank edits forbidden. Outside scope are treating a supplied flag as proof and granting general agent access.

- Given a representative with 2 identity proofs and power of attorney but only VAT and PAYE viewing and filing through 2027-12-31, when editing bank details, then the fields are read-only and both a direct bank write and a CIT edit return 403.
- Given 1 signed bank mandate revoked 1 second before approval, when checked again, then the edit is refused even with the old reference.

### E8e · Enforce representative kind eligibility and caps | REG-016 | Depends on E8b

Apply the pack's representative kind flags when a mandate is offered and again when it is accepted:
- an organisation-only kind may act only for an organisation client;
- an individual-representative kind must be held by an individual taxpayer.

Add a pack maximum of accepted mandates per client for each kind, for example one bookkeeper and one accounting officer, and recheck it at acceptance. Keep the existing per-representative client cap. Outside scope are delegated action enforcement and live professional registers.

- Given a public officer kind marked organisation-only, when an individual client offers it a mandate, then the offer fails with a field error.
- Given a bookkeeper kind limited to 1 per client and 1 accepted bookkeeper mandate, when a second bookkeeper accepts an offer from the same client, then acceptance fails and the first stays accepted.

### E8f · Suspend and withdraw representative roles | REG-016 | Depends on E8b

Add suspended and withdrawn states to representative roles, each with a reason and an independent checker.
- A suspended role cannot receive or accept offers. Its accepted mandates are ineffective while it is suspended, without being rewritten.
- Withdrawing a role ends every open mandate in the same transaction.
- When a client or representative reaches a terminal status, end their open mandates with the terminal-party reason in the closure transaction.
- A practice number is unique among active roles of the same kind.

Outside scope are live professional registers and staff-created mandates.

- Given a practitioner with 2 accepted mandates, when the role is suspended, then both mandates read as ineffective, and after reinstatement both are effective again without new acceptance.
- Given a client deregistered on 18 June, when the closure commits, then its open mandates are ended in the same transaction.
- Given an active practitioner holding practice number PR-000123, when a second taxpayer registers the same number for the same kind, then registration fails.

### Epic E9 · Verifiable certificates

### E9a · Sign registration credentials | REG-048 | Depends on E1b

Issue a W3C Verifiable Credential 2.0 for each completed taxpayer registration or activated type. Use standard-library Ed25519 signatures with JOSE, a stable serial per issuance and a local verification key. Outside scope are rendering documents and live signing services.

- Given 2 deliveries of one registration completion, when processed, then 1 signed credential exists and its signature verifies offline.
- Given a signed VAT credential, when the effective date changes by 1 day without a new signature, then verification fails.

### E9b · Revoke and replace credentials | REG-048, REG-037, REG-041, REG-045, REG-047 | Depends on E9a, E3d, E4d, E5c

Expose a Bitstring Status List 1.0 for credential verification. Honour terminal invalidation immediately. Process replacement requests from profile changes, reactivation and transfer, superseding the previous serial. Sign the formal notice on deregistration. Outside scope are publishing the underlying register and changing lifecycle decisions.

- Given 1 valid certificate, when a printed field changes and the replacement request is replayed, then the old bit is set and exactly 1 new serial verifies as current.
- Given 2 active credentials, when taxpayer deregistration commits, then both verify as revoked even before delivery retries and the resulting notice has its own serial.

### E9c · Encode a scannable verification link | REG-048 | Depends on E9b

Encode a short verification link as a QR symbol using a fixed format sized for the registry link. Return signature validity and current status separately without exposing the profile. Outside scope are general-purpose barcode support and scanning hardware.

- Given a known verification link, when encoded, then the symbol matches a fixed QR test vector and decodes to the same link.
- Given 2 signed certificates with 1 revoked, when their links are checked, then both signatures verify but only 1 certificate is current.

### E9d · Render the accessible certificate | REG-048 | Depends on E9c

Render a downloadable PDF from the issued credential with selectable text, reading order, serial, dates, QR symbol and a text link. Use the same data for the document and verification response. Outside scope are a web viewer and printing services.

Also in scope: let the owner download the current certificate at any time. A reprint returns the same serial and records who asked. Refuse a download when no credential is current, for example after closure. Issue a new serial only through the replacement triggers. Keep the verification link free of the TIN and profile data.

- Given 1 active registration, when the owner downloads its PDF, then the readable serial and the scanned QR link identify the same signed credential.
- Given an earlier PDF after replacement, when its text link is followed, then the old serial shows revoked and the replacement remains current.
- Given 1 current registration credential, when the owner downloads it 3 times, then all 3 PDFs show the same serial and history records 3 reprints.
- Given a deregistered taxpayer with only invalid credentials, when a download is requested, then it fails and no serial is created.

### E9e · Support offline QR verification | REG-048 | Depends on E9d

Provide a local verification bundle indexed by the scanned link and a verifier using the pinned issuer key. Report proof and last known status separately from live status. Outside scope are scanner hardware and claiming offline data is current.

- Given 1 registration PDF and its cached bundle, when the QR is scanned offline, then the signature verifies and the status timestamp is shown.
- Given the same serial revoked after download, when connectivity returns, then the signature still verifies but the live bit reports revoked.

### E9f · Issue verifiable closure documents | REG-045, REG-048 | Depends on E9d, E4g

Process taxpayer and single-type closure requests into accessible signed deregistration certificates and notices using the common PDF, QR and status pipeline. Limit revocation to the closed scope. Outside scope are reopening a terminal registration and printing services.

- Given 2 active types, when VAT alone closes, then its old serial fails immediately and its signed closure document scans while the other type stays valid.
- Given a taxpayer closed on 18 June, when the notice and certificate requests replay, then each document keeps 1 serial and both accessible PDFs show 18 June.

### E9g · Remind owners before credentials lapse | REG-048 | Depends on E9b, E1c

Let the pack give each credential family an optional validity period and reminder offsets. Record the end of validity in the signed credential and report the credential as lapsed after that day. Queue one reminder per credential serial and offset, so a replacement credential gets its own reminders. Remind about identity document expiry only when an expiry date is recorded, and never copy the document number into events. Outside scope are automatic renewal and status changes.

- Given a credential valid until 31 December with offsets of 30, 14 and 7 days, when the daily job runs twice on 1 December, then exactly 1 reminder for that serial is queued.
- Given that credential replaced on 10 December, when the job runs on 24 December, then the new serial gets its own reminder and the old serial gets none.

### Epic E10 · Special taxpayers and filing frequency

### E10a · Apply dated accreditation and exemptions | REG-007 | Depends on E2e

Store accreditation, validity dates and exemption scope for diplomats, missions, public international organisations and exempt bodies. Apply pack exemptions to the filing signal and monitor expiry daily. Outside scope are determining treaty rights and generating returns.

- Given a verified mission exempt from income tax from 1 May until 1 August, when approved on 1 May, then the profile shows both dates and the ordinary income tax filing signal is suppressed.
- Given no renewal by 1 August, when the daily job runs twice, then the exemption is suspended and 1 officer review task exists.

### E10b · Issue and revoke refund certificates | REG-029, REG-048 | Depends on E10a, E9d

Issue and renew signed VAT refund certificates for accredited diplomats, missions and international organisations. Record serial, dates, authorised signatories and pack ceilings. Expose validity to the simulated Refunds recipient and revoke on loss of accreditation. Outside scope are refund claims and payments.

- Given a valid mission with 2 authorised signatories, when its certificate is approved for 1 April through 30 June, then Refunds sees an active serial on 30 June and an expired one on 1 July.
- Given a renewed certificate, when accreditation is revoked on 15 May, then that serial is revoked immediately and its predecessor remains invalid.

### E10c · Record business succession | REG-030, REG-035 | Depends on E4d

Capture the predecessor TIN, name, type reference, transaction date, value and succession kind. Check the predecessor and signal outstanding debt to Compliance. On approved merger retain a permanent link to a distinct active successor. Outside scope are transferring balances and combining duplicate registrations.

Also in scope: when a succession is approved, mark the predecessor as taken over. Refuse later amendments to its registered name, company number and legal form, while still allowing contact and address changes. Record the lock with the succession reference in history.

- Given a going concern purchased on 1 May and a predecessor with unpaid debt, when the acquisition is recorded, then the validated predecessor links to the buyer and Compliance receives 1 alert.
- Given 2 active companies, when the merger into the second is independently approved, then the first becomes Merged, its successor link cannot change and the second keeps its TIN.
- Given an approved acquisition of a going concern, when an officer proposes a new registered name for the predecessor, then the amendment is refused citing the succession reference.
- Given the same predecessor, when its owner changes the email address, then the Tier 1 change commits normally.

### E10d · Escalate filing frequency exceptions | REG-028, REG-017 | Depends on E0b, E1c

Evaluate a pack guard on a proposed VAT frequency change. Route a gated supervisor recommendation to the statutory approver and send the approved frequency to Filing from the first eligible unopened period. Outside scope are changing open periods and filing returns.

Also in scope:
- Let the owner or a maker propose a frequency change, and let the owner view and withdraw their own open request.
- Hold one open change per registration, counting requests returned for correction.
- Bar the proposer and the recommending supervisor from the statutory decision.

- Given a quarterly VAT schedule and a gated monthly request, when the supervisor recommends it, then it enters the commissioner queue and quarterly filing remains in effect.
- Given June already open and July unopened, when the commissioner approves a 1 July start, then Filing receives 1 monthly schedule change from July and June stays unchanged.
- Given an open request returned for correction, when a second change is proposed for the same VAT registration, then it is refused with a reservation conflict.
- Given a supervisor who recommended the change and also holds the statutory approver role, when that supervisor approves it, then the decision is refused and the case waits for another approver.

### E10e · Extend statutory frequency exceptions | REG-028 | Depends on E10d

Apply pack guards and the statutory queue to non-VAT and seasonal exceptions. Retain the proposed start, require a separate statutory decision and use the first eligible unopened period. Outside scope are changing closed or open returns.

- Given a seasonal non-regular exception gated by the pack, when the supervisor recommends approval, then 1 case waits for the commissioner and no frequency changes.
- Given June already open, when the commissioner approves a June start, then the simulated consumer applies the change in the next eligible unopened period.

### E10f · Complete succession details | REG-030 | Depends on E10c

Validate acquisition, merger, demerger, incorporation of a sole proprietor and inheritance. Snapshot both predecessor names and the appropriate sub-account identifier where issued, and record going-concern status for VAT and risk review. Outside scope are deciding zero-rating and moving balances.

- Given 1 going concern with a legal name and a trading name, when acquired, then both names and the predecessor account remain readable after a rename.
- Given a sole trader incorporating or an heir taking over, when recorded, then each distinct succession kind keeps the predecessor TIN, value and date.

### E10g · Apply period ceilings to refund credentials | REG-029, REG-048 | Depends on E10b, E9e

Carry quarterly and annual pack ceilings into each issued and renewed diplomatic or international organisation credential and its accessible PDF. Reuse QR verification and immediate status checks. Outside scope are calculating refund entitlements.

- Given 1 accredited mission with 2 signatories and a quarterly ceiling, when issued for April through June, then its scanned PDF and signed claims agree on the period and ceiling.
- Given an annual ceiling on renewal, when accreditation ends on 15 May, then Refunds and live QR verification both show the renewed serial revoked.

### E10h · Guard repeated and reverting frequency changes | REG-028, REG-027 | Depends on E10d

Before a frequency change reaches the statutory queue, refuse three kinds of request:
- a request for the frequency already in effect;
- a return to the frequency held before the last change;
- a change within the pack's minimum interval since the last approved change.

Evaluate the pack turnover band for the requested frequency as a guard. Record whether the move is to more or less frequent filing as a warning on the request. Refusal reasons are stable codes. Keep the first-eligible-unopened-period rule. Outside scope are changing open periods and computing turnover.

- Given a quarterly VAT schedule, when the owner proposes quarterly again, then it fails with a same-frequency reason and no case is created.
- Given a change approved 200 days ago and a Republic of Example minimum interval of 365 days, when another change is proposed, then it is refused with the next permitted date.
- Given a monthly schedule that was quarterly before, when quarterly is requested, then it is refused as a reversion.

### E10i · Renew and extend dated accreditations | REG-007 | Depends on E10a

Let a scoped maker propose renewal or extension of an accreditation or exemption, and let an independent checker decide it against the current revision.
- A renewal needs a new end date after today. It may restore an exemption that the daily job suspended at expiry.
- An extension needs an active exemption and a new end date after the current one.

Record the action, reason, old and new end dates and the effective date in history. Re-apply the filing suppression when a suspended exemption is renewed. Outside scope are certificate reissue and changing the exemption scope.

- Given a mission exemption ending on 1 August and suspended by the daily job, when a checker approves a renewal to 1 August next year, then the exemption is active, the ordinary filing signal is suppressed again and history shows both end dates.
- Given an active exemption ending on 1 August, when an extension to 15 July is proposed, then it is refused.

### E10j · Suspend, revoke and restore accreditations | REG-007 | Depends on E10a

Add officer suspension, revocation and restoration of an accreditation, exemption or approved programme through a maker and a checker, with a reason and an effective date. Define the permitted moves in one table:
- active to suspended or revoked;
- suspended to active or revoked;
- expired to active only through renewal;
- revoked and withdrawn are terminal.

No edit may write the status directly. Reject any other move before a side effect. Restore or suppress the filing signal in the same transaction. Expose the effective status on a given day to consumers. Outside scope are appeals and relief reversal.

- Given an active exempt body, when a checker approves revocation effective today, then it is revoked, the filing signal returns to active and a later restoration is refused.
- Given a suspended exemption, when a direct move to expired is attempted, then a state error leaves history and the filing signal unchanged.

### E10k · List exemptions nearing expiry | REG-007, REG-040 | Depends on E10a, E3h

Expose a scoped officer list of accreditations, exemptions and programmes whose end date falls within a requested number of days. The window defaults to the pack warning lead. Sort by end date, then party name. Include the scope and current state. Refuse a non-positive window. Outside scope are certificate expiry and exports.

- Given 2 exemptions ending in 20 and 40 days, when an officer asks for 30 days, then only the first is listed.
- Given a window of 0 days, then the request is refused with a validation error.

### E10l · Decide special-status programme applications | REG-007, REG-012 | Depends on E10j, E13o

Let the pack define special-status programmes, for example an approved savings fund or an incentive scheme, each with:
- a checklist;
- required evidence;
- conflicting programmes;
- a default validity.

Submission needs a complete checklist, the required checksummed evidence, an existing taxpayer and no conflicting active programme. A reviewer may refer the application back with a mandatory reason. Approval needs a passed review recorded by a different person, an independent second approver and a fresh conflict check. Approval stamps the approval day and the validity end, and the programme then follows the E10j lifecycle. Edits are refused while the application awaits approval. Outside scope are relief calculation and contribution records.

- Given an application missing 1 required attachment, when submitted, then it fails naming the missing evidence and no review task exists.
- Given a passed review, when the same reviewer approves, then it fails. An independent approval on 1 May with a 10-year pack default sets validity to 30 April ten years later.

### Epic E11 · Exchange and open data

### E11a · Validate and export exchange metadata | REG-008 | Depends on E7b, E1b

Capture tax residencies, foreign TINs, Common Reporting Standard (CRS) classifications and ultimate parent links. Validate LEI structure and Mod 97-10 digits on save. Limit exchange extracts to the authorised recipient, fields and purpose. Outside scope are live directory lookups and international transmission.

- Given a valid 20-character LEI, when its last digit is changed, then the save fails and the original identifier remains in place.
- Given 2 current foreign residencies and 1 ended residency, when a permitted CRS extract runs, then both active country codes and their TINs appear as pairs and the ended pair is absent.

### E11b · Publish anonymous register statistics | REG-022 | Depends on E6b

Provide the same aggregate export through the API and command line. Group status counts by segment, activity, type and available demographic bands. Produce a TADAT POA 1 report with active ratios, duplicate outcomes and third-party match rates. Outside scope are identifiable rows and assessment scores.

- Given 8 active, 1 dormant, 1 deregistered and 2 quarantined records, when the report runs, then the active share of the verified register is 8 of 10 and neither interface includes personal identifiers.
- Given 3 possible duplicates cleared in 4 reviews and 9 matches in 10 checks, when both exports run, then both show 75% cleared and 90% matched.

### E11c · Preview migration errors by row | REG-022 | Depends on R14b

Read CSV and JSON batches through a shared dry run. Validate required fields and TINs and check repeated identifiers within the batch and against the register. Outside scope are writing records and correcting source data.

- Given a malformed TIN in row 2 and a repeated identifier in row 4, when previewed in either format, then both row numbers and reasons appear and no business records change.
- Given 3 valid rows including 1 identifier already assigned to another party, when checked, then 2 rows pass and the conflict reveals no other party's details.

### E11d · Import validated migration rows once | REG-022, REG-011, REG-010 | Depends on E11c, E6b

Reuse the preview checks at import time through the API and command line. Track source and row keys across retries, preserve existing TIN assignments and route incomplete historical identities to quarantine. Outside scope are overwriting live profiles and resolving conflicts automatically.

Also in scope: before commit, score the rows in a batch against each other. Use the pack name rule corroborated by birth date, company number or address, and group rows above the advisory band into clusters. An independent officer resolves each cluster in one of three ways:
- keep all rows as distinct parties, with a reason;
- exclude named rows;
- keep one row and skip the rest.

The uploading officer may not resolve their own cluster. Allow retrying only failed rows, keeping source and row keys, and record batch lifecycle events. Exact repeated keys stay errors from E11c.

- Given 5 eligible rows and an interruption after 2 commits, when the same batch resumes, then 5 distinct records exist and the first 2 retain their identifiers.
- Given 1 incomplete historical identity and 1 TIN claimed since preview, when imported, then the first stays quarantined, the second reports a conflict and neither becomes active.
- Given 2 rows with names scoring 92, the same birth date and different document numbers, when previewed, then 1 open cluster lists both rows and the batch cannot commit them.
- Given the officer keeps both rows as distinct with a reason, when the batch commits, then 2 parties exist and the reason is in history.
- Given the uploading officer tries to resolve their own cluster, then the decision is refused for separation of duties.
- Given 1 row that failed for an unavailable check, when failed rows are retried, then only that row reruns.

### E11e · Refresh entity metadata on request | REG-008 | Depends on E11a

Offer an optional local directory adapter for GLEIF Level 1 and 2 refresh on a checksum-valid LEI. Validate two-letter ISO residency codes and financial institution, active NFE and passive NFE classifications. Outside scope are live directory calls and overwriting reviewed links on failure.

- Given 1 valid 20-character LEI with refresh enabled, when saved, then the entity and parent snapshots link to that identifier.
- Given 2 active residencies, when refresh is disabled or unavailable, then both valid pairs still export and an invalid country or classification fails validation.

### E11f · Export gender and age bands | REG-022 | Depends on E11b

Complete both aggregate interfaces with gender and age bands, including unknowns, and a single diagnostic command or API call. Apply the same anonymity policy across all breakdowns. Outside scope are releasing individual demographics and grading assessments.

- Given 8 active, 1 dormant and 1 deregistered taxpayer, when both exports run, then totals reconcile across gender and age bands without names, birth dates or TINs.
- Given 2 quarantined rows, when the diagnostic runs with the same 10 verified taxpayers, then the active ratio stays 8 of 10.

### E11g · Profile register data quality | REG-022, REG-011 | Depends on E11c, E6b

Provide a read-only data-quality profile of live, dormant and suspended records through the API and the command line, bounded by a configurable record cap. It checks three dimensions:
- completeness: name, a contact channel, an address, and a TIN on active records;
- validity: TIN format and check digit under the pack;
- uniqueness: TIN, normalised identity number, case-insensitive email, and a company number shared by different parties.

Each finding carries a dimension, a severity and a record reference visible only to scoped staff. Aggregate counts can be exported without identifiers. Outside scope are correcting records and merging duplicates.

- Given 2 active records sharing 1 company number, when the profile runs, then 1 high-severity uniqueness finding references both and the aggregate export shows a count only.
- Given a cap of 500 on a register of 800, when profiled, then 500 records are examined and the result says it was truncated.

### E11h · Reconcile a register import to its source | REG-022 | Depends on E11d

Compare a source manifest (fingerprint, count and row keys) with [staged outcomes](../internal/migration/batch_store.go) and target references at one cutoff. Verify admitted TIN assignments, quarantine links and skip decisions. Flag pending, failed or unexplained rows before cutover. Expose a scoped, audited report through the API and migration CLI. Keep identifiers out of aggregate exports. Outside scope are live corrections and financial opening balances.

- Given 5 source rows with 2 admitted, 1 quarantined, 1 skipped and 1 failed, when reconciled, then all 5 are accounted for and the batch remains incomplete. Retrying the failed row successfully raises admissions to 3 without duplicating a target.
- Given matching totals but a missing source key, duplicate target or wrong TIN assignment, when checked, then reconciliation fails with a scoped row discrepancy and changes no taxpayer.

### E11i · Serve register statistics from a complete snapshot | REG-022 | Depends on E11f, E1j

Refresh anonymous aggregates under a job claim on a bounded reporting pool. Publish the cutoff and complete snapshot atomically. Serve both exports from that version. Outside scope are cross-module data and changes to anonymity rules.

- Given a complete snapshot and a failed refresh, when staff request statistics, then the API and CLI retain the same totals and cutoff while within the freshness limit. Beyond it both report unavailable.
- Given reporting connections are exhausted, when a refresh queues and a taxpayer lookup runs, then the lookup completes on reserved capacity and no export runs a live scan.

### Epic E13 · Complete registration and obligation rules

### E13a · Expose the subtype schema at opening | REG-003, REG-007, REG-034 | Depends on E12a, E2c, E10a

Return only applicable required fields when opening or resuming each configured subtype, including statutory charities and non-profits. Require a recorded Foreign Affairs accreditation number for accredited diplomatic profiles. Share the submission rules, remove conflicting generic checks and bind the immutable-form matrix to the new subtypes. Outside scope are new party kinds and replacing the TIN.

Also in scope:
- Let the pack name, per subtype and nationality, the identity document kinds allowed.
- Add a pack switch that makes the subtype mandatory for each party kind.
- Add an arrival date for individuals who are not nationals. It is required when the pack says so and may not precede the birth date.
- Return these rules in the opening schema.

- Given a trust and a private company, when opened, then only the trust requires trustee and beneficiary and only the company requires incorporation number and year end.
- Given 1 embassy and 1 statutory charity, when their forms open, then only the embassy requires a diplomatic accreditation number and each retains its applicable exemption scope.
- Given 1 mission, diplomat, trust, public body or international organisation, when a forbidden move to company or natural person is attempted, then ERR_IMMUTABLE_LEGAL_FORM_TRANSITION or its typed equivalent requires closure and fresh registration.
- Given the pack requires a subtype for individuals, when an individual draft without a subtype is submitted, then the subtype is identified as missing and nothing is reserved.
- Given a home national using a passport under the resident individual subtype and a diplomat using an identity card, when both are validated, then each document kind is refused with a reason naming the rule.
- Given a non-national resident with an arrival date before the birth date, when validated, then the arrival date is refused.

### E13b · Hold exact identity conflicts for review | REG-010, REG-024 | Depends on E12b, E12c

Keep the winning reservation. Persist a separate protected hold and controller case for every losing national ID, passport plus issuer or company key at submission and final review. Do not clear a still-conflicting key. Outside scope are disclosing another taxpayer and allocating a second TIN.

- Given 2 applications racing on 1 company key, when submitted, then 1 reserves and the other enters duplicate hold with 1 controller case.
- Given an active national ID or a dormant passport with the same issuer, when matched, then the application remains reviewable and TIN issue is blocked.

### E13c · Add corroborating fields to similarity scores | REG-010, REG-024 | Depends on E12c, E7a, E13a

Capture missing gender and trade number fields under pack policy. Score names with date of birth and gender for people and registration or trade number for businesses, including every alias. Make phonetic and similarity weights configurable, retain field contributions and rerun on final review. Outside scope are automatic rejection and changing exact reservations.

- Given 2 people with similar names and matching birth date and gender, when the combined score reaches the 95 block threshold, then a hold records all 3 contributions.
- Given 1 business alias and a trade number scoring 90 between 80 and 95, when reviewed, then both scores appear and approval remains possible.

### E13d · Show controllers every matching field | REG-010, REG-024 | Depends on E13b, E13c, E12d

Provide a scoped independent controller queue and accessible comparison view. Highlight exact conflicts and scored differences for each candidate including names, birth dates, identifiers and trade numbers. Give supervisors the advisory comparison. Outside scope are applicant access to matches and public searches.

Also in scope: show each candidate's current registration status and the allowed next step in the scoped controller view.
- An active party means the applicant may already be registered.
- A suspended party points to reactivation.
- A terminal party points to its record and history.

The applicant still sees only a generic reason.

- Given 1 held application matching 2 taxpayers, when the independent controller opens it, then both appear alongside the applicant with each conflict highlighted.
- Given 1 advisory score of 90 between 80 and 95, when the supervisor opens review, then the contributing field scores appear side by side without a blocking flag.
- Given a held application matching a suspended party, when the controller opens it, then the candidate shows Suspended with a reactivation hint and approval stays blocked.
- Given the same application seen by the applicant, then no candidate status or identifier appears.

### E13e · Sign duplicate dispositions | REG-017, REG-024 | Depends on E13d

Bind each controller disposition to the revision and actor with a verifiable signature. Require reasons, attach final distinct clearance to supervisor review, route confirmed duplicates to independent rejection or a separately approved link to the existing record and retain requests for evidence. Outside scope are combining separate legal persons and bypassing a reservation.

- Given 1 remaining match, when the controller signs a justified distinct decision, then supervisor review opens with the signed clearance and a changed reason fails verification.
- Given 1 confirmed duplicate, when the controller recommends rejection, then the controller cannot approve their own decision and an independent rejection or merge records the reason without issuing another TIN.

### E13f · Bind legal advice to the dossier | REG-025, REG-021 | Depends on E12d

Preserve the questions, written opinion, attachment digests and legal officer identity as immutable evidence through resubmission and final approval. Resume processing once the opinion is complete and any requested applicant evidence has arrived. Record active time and time on hold separately. Only active time counts towards the 48-hour digital VAT limit. Outside scope are legal research and waiving other holds.

Also in scope:
- Let the referring supervisor withdraw an open legal referral with a reason. Withdrawal clears only the legal hold, resumes the clock and is written to history. An answered referral cannot be withdrawn.
- Let the pack list amendment fields that require a legal referral. An amendment changing such a field cannot be approved until a referral on that revision has a recorded opinion.

- Given 1 pending referral, when the officer returns an opinion without required attachments, then the clock remains paused and approval stays blocked.
- Given 2 hours of work and 3 on hold, when the complete opinion returns and registration finishes, then the supervisor is notified and the taxpayer dossier retains the immutable opinion and both durations.
- Given an open referral, when the supervisor withdraws it with a reason, then the legal hold clears, the time on hold stops and the legal queue no longer lists it.
- Given an answered referral, when withdrawal is attempted, then it conflicts.
- Given a pack-listed field changed by an amendment, when a checker approves without an opinion, then approval is refused and the application stays held.

### E13g · Reject terminal TIN claims explicitly | REG-001 | Depends on E11d

Distinguish a forbidden reuse attempt from an ordinary identity conflict in registration and migration. Check the permanent reservation at preview and commit, including death, dissolution and deregistration, without identifying the former holder. Outside scope are recycling identifiers and changing checksums.

- Given 1 deceased taxpayer's TIN, when claimed for another party on import, then the row reports ERR_TIN_REUSE_FORBIDDEN and no new assignment exists.
- Given 1 deregistered or dissolved taxpayer, when registration attempts reassignment, then the same reuse error leaves the permanent reservation intact.

### E13h · Bind verified digital identities | REG-004, REG-009 | Depends on E13a

Accept a verified national eID assertion through a local adapter. Store a tokenised or hashed reference under pack policy. Pre-fill legal name, birth date, gender, citizenship and vital status read-only and waive manual identity-document review only for verified claims. Outside scope are operating an identity provider and bypassing duplicate checks.

- Given 1 authenticated resident, when registration opens, then all 5 verified attributes appear locked and no manual ID review is requested.
- Given 1 changed birth date or unverified assertion, when submitted, then the altered identity cannot use the verified shortcut.

### E13i · Process civil death notifications | REG-004, REG-042 | Depends on E4e, E13h

Match authenticated death notifications by verified identity. Flag the estate and closure case, link the executor and send a stop instruction for automatic non-filer penalties to a simulated consumer without approving closure. Outside scope are administering estates and computing penalties.

- Given 1 matched person and 2 deliveries of the death event, when processed, then 1 case links the executor and the consumer records 1 penalty stop.
- Given 1 unmatched death notification, when processed, then no taxpayer is marked deceased and no stop is sent.

### E13j · Open simplified digital VAT applications | REG-006 | Depends on E12a, E11a

Provide an online-only non-resident supplier and deemed marketplace track for cross-border consumer digital and remote services. Accept corporate facts, LEI or home TIN and foreign settlement details. Waive domestic address, bank and fiscal representative unless the pack requires them. Outside scope are temporary trader passes and domestic supplier concessions.

- Given 1 overseas SaaS supplier using a home TIN or a marketplace using an LEI, when submitted online with foreign banking, then both pass completeness without domestic details.
- Given a pack requiring a local representative, when a supplier omits it, then that requirement appears without imposing a domestic bank account.

### E13k · Issue digital VAT within the pack deadline | REG-006 | Depends on E13j, E1c, E13f

From submission, count only active processing towards the pack deadline. Pause for applicant evidence or legal advice and resume when all requested material arrives. Record active time and time on hold separately. Queue independent review before the deadline and escalate at risk of breach. Issue the single TIN scoped to simplified VAT and filter all automatic and later obligations while that scope alone applies. Outside scope are waiving review and assessing returns.

- Given a complete verified SaaS or marketplace submission with review completed after 47 active hours, when approved, then its digital VAT TIN issues within the default 48 hours and replay cannot issue another.
- Given 46 active hours, when the applicant supplies evidence after 4 hours and a subsequent legal referral takes 3 hours, then processing resumes with 46 active hours, 7 hours on hold and 2 hours left under the default limit.
- Given 1 supplier registered only on this track, when filing signals and type requests are evaluated, then only simplified VAT returns are allowed and CIT and PAYE stay suppressed.

### E13l · Extend verification adapters | REG-009 | Depends on E7e

Add synchronous and queued ownership, telecom and utility checks to the existing civil, company and bank dispatch rules. Keep each result bound to its revision and authorised field set. Outside scope are live agencies and blanket data grants.

- Given 1 company with an ownership declaration, when the register responds immediately, then the result attaches to the submitted ownership revision.
- Given 2 delayed telecom and utility checks, when callbacks arrive after a correction, then neither clears the newer revision.

### E13m · Fetch verified company details on entry | REG-009 | Depends on E13l

Use the incorporation number to fetch and check name, incorporation date, status and directors through the company adapter. Bound the immediate response by 3 seconds and queue a correlated retry on timeout. Outside scope are live directories and replacing reviewed records silently.

- Given 1 incorporation number with a responsive registry, when entered, then all 4 facts return verified within 3 seconds.
- Given a reply taking more than 3 seconds, when the deadline expires, then 1 asynchronous check remains pending and capture continues.

### E13n · Enable independent documentary fallback | REG-009 | Depends on E13m

Route offline checks to an officer with protected documentary evidence, reason and revision. Retain retry history and prevent a late reply from overwriting the reviewed outcome. Outside scope are automatic clearance and overrides of unrelated holds.

- Given 1 submitted company during an outage, when an officer supplies no evidence, then the pending check remains retryable and approval waits.
- Given 1 supported manual decision, when a late retry arrives, then the audit retains both outcomes and the officer decision stands.

### E13o · Store checksummed application evidence | REG-023, REG-036 | Depends on E2f, E13f, E13n

Accept scanned and digital attachments from owners and assisted officers. Protect content, bind SHA-256 digests to the application revision and resolve walk-in, shared bank confirmation and legal references against the stored evidence. Outside scope are operating scanners and public file links.

Also in scope: screen every file before it is accepted.
- Check the declared type against a pack allow-list and enforce a pack size limit.
- Reject empty files, and content whose signature does not match its type.
- Run a malware scan through a local adapter. Evidence pending a scan or found infected never counts towards completeness.
- Apply pack expiry and maximum-age rules to dated evidence.
- A storage or scanner outage refuses the upload with 503 and never diverts the file to another store.

- Given 1 officer saving a partial multi-page business application with 2 scans, when a new session resumes by reference, then every saved field and both verified digests remain.
- Given 1 changed power of attorney attachment, when a walk-in submission is checked, then the digest mismatch blocks use as proof.
- Given a 6 MB file under a 5 MB limit, when uploaded, then it is refused with the limit named and nothing is stored.
- Given a file declared as PDF whose bytes are an image, when uploaded, then it is refused.
- Given the scan adapter reports infected, when the draft is checked, then the item counts as missing and the applicant sees a safe reason.
- Given the scan adapter is unavailable, when a file is uploaded, then the response is 503 and no evidence row exists.

### E13p · Issue one acknowledgement receipt | REG-023 | Depends on E13o, E9a

Bind a signed receipt to the first committed submission, including held applications. Return the same original on transport replay and record every explicit reprint with a DUPLICATE COPY watermark. Outside scope are physical printers and replacing the registration certificate.

- Given 2 concurrent submissions of 1 draft, when committed, then exactly 1 original verifies against the submitted revision and altered content fails verification.
- Given 1 issued receipt, when printed again, then the output reads DUPLICATE COPY and history records who requested the copy.

### E13q · Generalise tax type policies | REG-012, REG-039, REG-041 | Depends on E12a, E13k, E4g

Extend validated pack definitions and eligibility across corporate and personal income, VAT or GST, payroll and withholding, excise, presumptive or turnover, environmental or carbon and customs types. Persist provisional flags and reuse the existing change and closure workflows for each. Outside scope are rate calculation and tax assessment.

Also in scope: for each enabled type the pack declares three things.
- The types that must already be active, or be requested in the same batch.
- Advisory companion types.
- Whether the type may be suspended, reinstated or closed on its own.

Evaluate prerequisites with eligibility and return a safe reason. Show companions as advice only. Refuse a forbidden status move before any case, reservation or event exists. Fail closed when the type has no pack definition.

- Given 1 company and 1 individual, when evaluated for their respective income types, then each receives the applicable eligibility and provisional flag.
- Given a pack enabling turnover and carbon accounts, when 2 eligible registrations are approved and 1 is later amended and closed, then the sibling stays active under the same TIN.
- Given a pack where payroll requires active income tax, when an employer without income tax requests payroll alone, then the batch is refused with reason `prerequisite_missing`, and requesting both together succeeds.
- Given a pack marking withholding accounts as not suspendable, when an owner proposes suspension, then the proposal is refused and no case or reservation exists.
- Given a type missing from the pack, when a reinstatement is approved, then it is refused and the type stays Suspended.

### E13r · Assign optional sub-account numbers | REG-012, REG-030, REG-031 | Depends on E13q, E7a, E10f

Issue stable unique FINs where configured. Allow branch payroll and VAT accounts under a master TIN, retain historical references and resolve predecessor FINs on succession. Outside scope are separate branch TINs and payroll calculation.

- Given 25 branches under 1 TIN, when 2 outlets request separate payroll accounts, then each has a distinct FIN and the parent TIN is unchanged.
- Given 1 going concern with a VAT FIN, when ownership changes, then succession keeps that predecessor FIN even after closure.

### E13s · Enforce income starts and backdating limits | REG-012, REG-027 | Depends on E13q, E6e, E13o

Support pack-selected commencement or approval for income tax and bound ordinary backdating by type. Require evidenced supervisor or commissioner authority for exceptions and preserve approved compulsory starts. Send the fiscal start to simulated Filing. Outside scope are recalculating assessments and waiving liability.

Also in scope: each type may declare a start-day alignment (any day, or the first of the month) and its own forward horizon. Without its own horizon it uses the shared 90-day horizon. A later request that omits its start defaults to the next aligned day. A misaligned or out-of-horizon start is refused with a safe reason.

- Given 1 historical commencement within the ceiling, when CIT activates under the commencement rule, then Filing receives the commencement fiscal year and the approval rule instead starts at approval.
- Given a date 1 day beyond the ceiling, when requested without and with authorised override, then only the evidenced exception succeeds and its approver is recorded.
- Given income tax aligned to the first of the month, when a request on 18 June omits the start, then the start is 1 July, and an explicit 18 June start is refused with `start_not_aligned`.
- Given VAT with a 30-day horizon and payroll on the shared 90 days, when both request a start 45 days ahead, then VAT is refused with `beyond_start_horizon` and payroll is accepted.

### E13t · Apply VAT calendar start rules | REG-012, REG-027 | Depends on E13s

Calculate the first day of the first or second calendar month after approval for VAT and GST. Reject unauthorised earlier starts, retain a proven force date and reuse scheduled activation. Outside scope are changing historical assessments and redefining voluntary thresholds.

- Given VAT approved 18 June, when the next-month rule applies, then the start defaults to 1 July and 30 June is rejected without authority.
- Given the same approval under the second-month rule, when evaluated, then the ordinary start is 1 August and a compulsory order effective 1 April keeps 1 April.

### E13u · Calculate filing cadences by type | REG-012, REG-027, REG-028 | Depends on E13t, E10e

Derive monthly, every two months, quarterly, semi-annual, annual and non-regular or occasional schedules from the pack at activation. Persist the first period and respect approved exceptions. Make period bounds reusable for closure. Outside scope are filing returns and moving opened periods.

Also in scope: remove the silent monthly fallback. A type the pack marks as scheduled must have a configured cadence; otherwise activation is blocked with a recorded reason and retried by due work once the pack is fixed. Exempt, dormant and occasional registrations store no recurring cadence. Every first period is clipped to the effective start.

- Given VAT starting 1 July, when the monthly policy applies, then the first period starts 1 July and a full year has 12 periods.
- Given a taxpayer starting a full fiscal year, when each remaining cadence is selected, then scheduled counts are 6, 4, 2 and 1 respectively and occasional filing creates no recurring periods.
- Given an annual income type with no pack cadence, when due work activates it, then activation is blocked once with a reason and no monthly first period is stored.
- Given a dormant company approved for corporate income tax, when activated, then no recurring cadence is stored and the activation event says so.

### E13v · Activate mandatory types on approval | REG-012, REG-006 | Depends on E13u, E13k, E10a, E1d

Evaluate the subtype matrix in the taxpayer approval transaction. Create and activate mandatory accounts with their statutory start, frequency and provisional flags, scheduling future starts without duplicate elective requests. Apply special exemptions and scope. Emit one activation event per effective type to Filing. Outside scope are adding unrequested voluntary accounts and generating returns.

- Given 1 newly approved company with 2 immediately mandatory types, when approval commits twice, then 2 active accounts with calculated frequencies produce 2 distinct Filing activations.
- Given 1 digital-only supplier, when the general company matrix would add CIT and PAYE, then only simplified VAT activates.

### E13w · Require voluntary VAT evidence | REG-012 | Depends on E13t, E13o

Apply pack documentary guards to below-compulsory VAT elections on both onboarding and later requests. Check current evidence before independent approval. Outside scope are changing threshold amounts and compulsory orders.

Also in scope: extend the documentary guards beyond the voluntary VAT band to every enabled type and eligibility outcome. Examples are proof of turnover for directly eligible VAT and an accreditation letter for exempt bodies. Return the required evidence list with each eligibility decision. Block submission until every item is attached, and block independent approval until every item is verified as current.

- Given turnover of 100,000 below the 500,000 compulsory threshold, when voluntary VAT is elected without required proof, then supervisor approval is blocked.
- Given the same election with valid evidence, when independently approved on 18 June, then the next-month rule starts VAT on 1 July.
- Given VAT directly eligible at a turnover of 500,000, when requested without proof of turnover, then the batch is refused naming the missing evidence.
- Given all required evidence attached but one item unverified, when the checker approves, then approval fails until that item is verified.

### E13x · Combine segmentation facts | REG-013, REG-003 | Depends on E5a, E2g

Evaluate declared or assessed turnover, assets, tax paid, employee count and strategic ISIC sectors together under pack rules. Retain the decisive facts and reasons across all size and high-wealth bands. Outside scope are estimating missing assessments and moving the home office.

Also in scope: let the pack set a minimum and a maximum size segment per subtype, applied after the turnover bands. For example, public bodies are always large and resident individuals are never large. Record the subtype rule in the segment reasons.

- Given declared turnover below 10,000,000 and an assessment at that large threshold, when reassessed, then the large classification records the decisive assessment.
- Given 2 otherwise equal taxpayers differing in headcount and tax paid, when a configured rule distinguishes them, then both results explain the relevant facts and thresholds.
- Given a public body with turnover in the small band, when segmented, then the result is large and the reasons name the subtype rule.
- Given a resident individual with large-band turnover and a subtype maximum of medium, when segmented, then the result is medium.

### E13y · Schedule annual segmentation with hysteresis | REG-013 | Depends on E13x

Run annual classification once per taxpayer and year with catch-up. Persist consecutive years below the boundary, reset on recovery and apply the configured cooling period before recommending demotion. Outside scope are committing office changes and altering prior assessments.

- Given a large taxpayer below threshold for 1 year under a 2-year rule, when the annual job repeats, then no demotion is recommended and the count stays 1.
- Given the same taxpayer below threshold for 2 consecutive years, when evaluated, then 1 demotion is recommended while an intervening recovery resets the count.

### E13z · Open transfers from segmentation decisions | REG-013, REG-037, REG-046 | Depends on E13y, E5f

Feed threshold crossings, approved strategic sector changes and cooled demotions into the verified transfer workflow with target segment and office. Deduplicate concurrent profile and annual recommendations. Outside scope are bypassing losing or receiving office decisions.

- Given 1 assessed or declared turnover crossing the large threshold, when evaluated twice, then 1 pending transfer names the configured large office.
- Given an approved move into strategic sector 4690, when both profile and annual processing run, then 1 transfer case opens and the current office remains unchanged until acceptance.

### Epic E14 · Complete registry services and exchanges

### E14a · Collect linked fraud signals | REG-018, REG-036 | Depends on E7e, E13o, E12b, E2f

Compare bank and physical address reuse across unrelated TINs at registration and high-risk change. Require a bank confirmation letter for a shared account on either path and retain a protected risk signal. Outside scope are revealing the other holder and automatically rejecting relatives.

- Given 2 TINs using 1 account, when the second proposes it, then the shared flag and signal persist and clearance needs a bank letter.
- Given 2 unrelated companies with the same address and distinct accounts, when screened, then address reuse is recorded independently of bank reuse.

### E14b · Score ownership and entry risk | REG-018, REG-036 | Depends on E14a, E10f, E7d, E13v

Add disqualified and repeat debtor directors, young or high-risk beneficial owners and rapid VAT refund sector entry to deterministic pack scoring. Include shared accounts and addresses, score before registration and on high-risk edits, and retain every contribution by revision. Outside scope are inferred affiliations and statistical models.

- Given a VAT applicant with a shared account and a director linked to 2 liquidated debtors, when scored, then the tier is HIGH and both factors are retained.
- Given 1 high-risk ownership amendment introducing a young controller, when submitted, then a new assessment records that contribution without changing the prior score.

### E14c · Require a site visit and alert both recipients | REG-018, REG-017 | Depends on E14b

Block high-risk approval pending verified site evidence. Deliver distinct idempotent alerts to simulated Compliance and Customs at assessment, including pre-TIN cases. Outside scope are conducting visits and accepting the visit as final approval.

Also in scope: when the final risk tier for the submitted revision is HIGH or above, approval needs an independent checker who also holds the supervisor role. A missing or stale assessment is recomputed in the approval transaction and never defaulted. Add a read-only approval policy view that tells a checker three things without revealing other parties' data:
- the tier;
- the requirements;
- whether they personally are barred.

- Given 1 shared bank and a director linked to 2 liquidated debtors, when a VAT application scores HIGH, then both recipients receive 1 alert and approval waits for the visit.
- Given 1 completed site visit, when evidence is verified and the assessment retried, then independent review can proceed without repeating either alert.
- Given a HIGH-tier application in office A, when a checker without the supervisor role approves, then approval is refused with a role error and the refusal is audited.
- Given the same application, when an independent supervisor-checker in office A approves, then the taxpayer completes atomically.
- Given a MEDIUM-tier application, when its maker reads the policy view, then it shows "independent checker" and marks the maker as barred.

### E14d · Explain every automated risk decision | REG-018 | Depends on E14b

Show scoped supervisors a review view and API with all contributing facts, weights, rule versions and outcomes for registration and high-risk changes. Preserve the reviewed revision for contest. Outside scope are exposing linked dossiers and changing policy from the review screen.

- Given 2 liquidated debtor links and a shared account, when the supervisor opens the HIGH assessment, then every contribution can be traced to the scored revision.
- Given 1 superseding assessment, when the prior decision is reviewed, then its original factors and total remain unchanged.

### E14e · Build the accessible registration journey | REG-015, REG-023 | Depends on E13o, E13p, E13a, E13h, E13m

Serve a responsive WCAG 2.1 AA self-service registration form using the same documented backend, including locked eID attributes, company lookup, subtype fields, evidence, errors, draft resume, submission and receipt. Test keyboard navigation, labels, focus, contrast, error announcements and reflow. Outside scope are a separate backend and a native mobile app.

- Given 1 incomplete business draft, when a keyboard user resumes on a narrow screen, then the saved values remain and focus reaches each named error in order.
- Given 1 valid application, when submitted by keyboard, then the user can reach the acknowledgement and download 1 receipt without a pointer.

### E14f · Keep micro registration below the screen budget | REG-015 | Depends on E14e

Provide the complete micro registration flow through progressively enhanced mobile forms and a local USSD session adapter. Share validation and resume references. Count all transferred resources per screen without requiring JavaScript. Outside scope are carrier contracts and device-specific applications.

- Given 1 micro trader with scripting disabled, when completing the mobile journey, then every screen transfers less than 50 KB and submission returns 1 reference.
- Given the same minimal inputs through USSD, when the last step is retried, then all screens stay below 50 KB and only 1 application is submitted.

### E14g · Capture signed packets offline | REG-015 | Depends on E14f

Cache the assisted micro form and versioned pack schema on the field client. Validate locally, sign the officer packet and encrypt the durable queue using platform cryptography. Outside scope are third-party client packages and remote device administration.

- Given 1 disconnected field officer, when a required identity field is absent, then local validation identifies it and saves no submission packet.
- Given 1 valid micro registration, when the client restarts offline, then 1 encrypted signed packet remains and no clear profile appears in queue storage.

### E14h · Synchronise field packets once | REG-015 | Depends on E14g

On reconnect submit the queued packet automatically. Verify officer scope, signature and schema, decrypt for normal assisted capture and retain a durable replay key. Report stale or tampered input safely. Outside scope are bypassing duplicate checks and silent overrides.

- Given 1 queued packet and a lost reply, when connectivity returns twice, then 1 application exists and the same reference clears the local queue.
- Given 1 altered packet, when synchronised, then verification fails and no draft or TIN is created.

### E14i · Return public TIN and VAT validity | REG-019, REG-045 | Depends on E13r, E4g

Implement a rate-limited public projection by TIN or VAT number. For business and VAT lookups return current status, registered legal or trade name, effective date and any cessation date. Limit individual replies to boolean validity and status, without dates or signed proof. Apply pack privacy rules and omit protected fields from errors. Outside scope are browsing by name and bulk downloads.

- Given an active business with 1 VAT number, when queried before suspension, during suspension and after deregistration on 18 June, then the replies show Active with its name and start, Suspended and finally Deregistered with 18 June.
- Given an individual TIN deregistered on 18 June, when queried, then only validity and Deregistered status appear with no cessation date, signed proof, name, address, birth date or banking data.

### E14j · Sign and time public consultations | REG-019 | Depends on E14i, E9a

Bind a signed, timestamped consultation reference to the disclosed result only for business and VAT lookups. Exercise the full API with fixed local data and measure elapsed time against the 200 ms budget. Test the rate limit before data retrieval. Outside scope are storing buyer identities and public profiling.

- Given 1 active VAT lookup by a buyer, when completed, then the name, effective date and verifiable token arrive in under 200 ms and changing the status invalidates the proof.
- Given an individual lookup, when the API returns the result, then it returns only validity and status and issues no signed proof.
- Given a client at its pack limit, when it sends 1 more lookup, then the request is throttled without disclosing a result.

### E14k · Provide a public web lookup | REG-019, REG-045 | Depends on E14j, E14e

Add an accessible web form using the limited public API and its rate limit. Show dated results, any cessation date and signed consultation proofs only for business and VAT lookups. Show only validity and status for individuals. Outside scope are login requirements and public directory listings.

- Given a business deregistered on 18 June, when a buyer submits its TIN, then the page shows Deregistered and 18 June with the signed reference.
- Given 1 individual TIN, when submitted, then the page and its response data disclose only validity and status.

### E14l · Enforce segment and district access | REG-017 | Depends on E13z, E5c

Combine role, district, office and segment policy on dossier reads, searches, protected fields and writes. Deny and log mismatches without leaking existence, including after transfer. Outside scope are altering taxpayer classifications and granting permanent exceptions.

Also in scope: mask protected fields on every staff read path, including lists, searches, lookups by TIN and dossier views.
- Identity numbers, phone numbers and bank references show only their last 4 characters.
- Names show as the first name plus initials.
- Email shows as the first character plus the domain.

A pack-defined unmask permission per field kind lifts the masking. Revealing a full value is a separate protected read with a purpose.

- Given 1 regional officer sharing an office with a large taxpayer but lacking large-segment scope, when reading or modifying the dossier, then both attempts are denied and logged.
- Given 1 completed move from A to B, when an officer limited to A searches, then the old dossier no longer appears.
- Given an officer without unmask permission, when listing applications, then every identity number shows as `*****6789` and no full value appears.
- Given a supervisor with unmask permission, when revealing one bank reference with a purpose, then the full value returns once and 1 protected read is recorded.

### E14m · Grant audited emergency access | REG-017 | Depends on E14l, E2l

Accept an explicitly authorised, time-limited emergency grant for a specified dossier, purpose and action. Log justification, issue and use, alert the simulated security recipient and enforce expiry and separation of duties. Outside scope are permanent role changes and self-issued exceptions.

- Given 1 out-of-district large taxpayer, when an officer uses a justified read grant, then the read succeeds with an audit entry and alert while a write fails.
- Given 1 expired emergency grant, when reused, then access is denied and logged even in the same session.

### E14n · Enforce review on high-impact changes | REG-017, REG-021 | Depends on E7e, E13v, E5f, E6a, E13e, E2i

Clear Tier 2 branch and director changes on a definitive automated match alone. Send failed or inconclusive checks for independent review with documentary evidence. Bar contributors from approving any Tier 2 or higher change. Always require step-up authentication, documents and independent approval for Tier 3 changes, including tax-type and beneficial ownership edits. Check contributor separation across force, transfer, suspension, closure, duplicate merge and succession decisions. Outside scope are low-risk contact updates and relaxing contributor checks.

- Given 1 officer contributing to a forced registration, duplicate merge, suspension, closure or transfer, when also holding the checker role, then every self-approval is rejected.
- Given a failed or inconclusive branch or director check, when a contributor tries to approve with documents, then approval fails and independent review remains pending.
- Given a definitive automated match, when a request also adds a tax type or beneficial owner, then it still needs Tier 3 proof and independent approval.

### E14o · Reconstruct effective taxpayer history | REG-020 | Depends on E2k, E7e, E13r, E7b

Extend the profile history index to related attributes, ownership and type registrations. Resolve both times in a scoped as-of read using existing immutable revisions and dated memberships. Outside scope are replacing historical facts and unrestricted exports.

- Given a company changing name, address and year end twice over 5 years, when queried as of 2024-06-30, then all 3 values match the version in force on that date.
- Given 1 backdated correction recorded after 2024-06-30, when the same effective date is queried before and after recording, then only the later view includes it and unchanged bank, ownership and type versions remain exact.

### E14p · Capture complete mutation evidence | REG-020 | Depends on E14o, E14m, E2l

Use the common writer on non-profile mutations. Verify coverage against the operation inventory, including service jobs, task acknowledgements, clearance, credentials and relationship changes. Outside scope are recording raw sensitive values in logs and collecting unrelated device information.

- Given 1 officer approval of a transfer, when committed, then the audit identifies the channel, actor, device or IP, reason, time and both versions.
- Given 1 automated suspension cancellation on day 15, when persisted, then the service identity, channel, origin, time, reason and both states survive restart.

### E14q · Chain and verify immutable audit records | REG-020 | Depends on E14p

Link audit entries with SHA-256 over canonical content and the preceding digest in commit order. Add a verification checkpoint for the pre-existing archive. Include protected reads and state writes. Verify continuity against a retained head and handle rollback and concurrent writers. Outside scope are rewriting existing rows and operating external storage.

- Given 2 concurrent committed mutations, when verified after restart, then both appear once in an unbroken chain.
- Given 1 missing or altered entry in a test copy, when verified against the saved head, then the first broken link is identified and a rolled-back write creates no gap.

### E14r · Show the protected amendment comparison | REG-033, REG-036 | Depends on E2b, E8d, E13o, E14e

Render the scoped review API as an accessible before and after table with attachments. Preserve entity and field paths for nested changes. Apply walk-in read-only permissions to bank controls on assisted forms. Outside scope are showing unchanged fields and expanding reviewer scope.

- Given 3 changes among 60 corporate fields, when the supervisor opens the API and screen, then each shows exactly 3 highlighted pairs with their supporting attachments.
- Given 1 walk-in without signed bank authority, when opening the assisted edit, then bank fields are read-only and a forged submission also fails.

### E14s · Truncate all filing cadences | REG-043 | Depends on E4h, E13u, E1e

Derive the active period from the approved frequency and start, including occasional obligations. Deliver committed truncate and restore instructions in order to simulated Filing after restart and prove rollback cannot leak instructions. Outside scope are assessing final liabilities and deleting filed returns.

- Given monthly VAT ending 18 June, when the case opens that day, then Filing receives 1 to 18 June due 28 June and cancels July onward.
- Given a quarterly or occasional obligation spanning 18 June, when the decision is rejected or withdrawn, then the correct original period is restored once even after a delivery retry.

### E14t · Guard clearance and credential transitions | REG-014 | Depends on E9f, E10g, E13e, E5c, E3f

Use explicit permitted transitions and transactional versioned events for clearance and credential changes including handover, revocation, replacement and expiry. Reject invalid moves before any side effect. Outside scope are changing the meaning of completed decisions and issuing unsigned documents.

- Given 1 pending clearance with failed gates or a revoked credential, when moved directly to completed or valid, then a state error leaves history and outbox unchanged.
- Given 1 valid replacement, when committed, then revocation and new issuance produce 2 ordered CloudEvents and a failed commit leaves neither.

### E14u · Complete lifecycle event routing | REG-014, REG-049 | Depends on E14t, E4i, E13v, E5f, E1e, E14s

Check taxpayer, type, application and maintenance transition paths including new special flows against a transition inventory. Close missing guards or atomic event writes. Exercise each path through the subscription dispatcher. Outside scope are deploying brokers and delivering uncommitted data.

- Given 1 draft, when an API attempts direct deregistration, then ERR_INVALID_STATE_TRANSITION or its typed equivalent leaves both state and outbox unchanged.
- Given 1 valid change in each of the 6 lifecycles, when committed and replayed, then each subscriber observes the matching versioned event once and rollback produces none.

### E14v · Publish trader registrations and updates | REG-002, REG-050 | Depends on E12e, E13v, E14u

Map the approved trader, TIN, optional linked code, importer and exporter roles, status, address and communication fields to authorised WCO Party objects. Send registration and subsequent changes to simulated Customs and expose both identifiers in authorised Party reads. Outside scope are issuing customs permits and live border connections.

- Given 1 business approved for income tax and import or export, when registration completes, then Customs receives its single master TIN as primary Trader ID with the applicable roles.
- Given 1 linked customs code, when the business address changes, then the update and Party read carry both identifiers and the new authorised address.

### E14w · Reconcile incoming customs changes | REG-050 | Depends on E14v, E8c

Accept authenticated versioned Party, Address, Communication, status and importer or exporter updates from Customs. Match the active identifier, apply registry controls, send confirmed changes back once and suppress stale echoes. Outside scope are bypassing approval and modifying customs declarations.

- Given 1 trader with 2 successive contact updates, when the older message arrives last, then only the newer authorised details remain and no echo loop starts.
- Given 1 importer granted export classification, when the same inbound update is received twice, then the reviewed profile and outgoing acknowledgement show both roles once.

### E14x · Exchange broker mandates and trusted tiers | REG-050 | Depends on E14w, E14b

Verify the broker role under the pack and map authorised customs-broker grants, revocations and AEO tiers in both directions using scoped mandates and trader revisions. Recompute the trusted-trader component of risk on receipt. Outside scope are awarding accreditations and granting domestic filing powers.

- Given a trader granted AEO Tier 1 then Tier 2, when both changes arrive, then the risk profile reflects Tier 2 and retains both decisions.
- Given 1 broker mandate, when Customs reports revocation, then authority ends and the next outbound snapshot omits the grant.

### E14y · Deliver customs holds within one minute | REG-050 | Depends on E14v, E3f, E4g, E4i

Prioritise VAT and customs suspension and deregistration events on commit. Deliver the hold instruction to simulated Customs, record elapsed time and retry outages in order with a visible missed deadline. Outside scope are processing imports and overriding a customs decision.

- Given 1 VAT suspension for non-compliance, when committed with Customs available, then Customs receives a hold on new declarations within 60 seconds.
- Given 1 customs deregistration, when delivered twice, then the first hold arrives within 60 seconds and replay causes no second action.

### E14z · Complete special self-service journeys | REG-015, REG-006, REG-016 | Depends on E14e, E13k, E8c

Connect the simplified supplier form and client mandate controls to the accessible portal. Support grant, inspection, scope replacement and immediate revocation in the current session. Outside scope are managing professional licences and filing returns.

- Given 1 non-resident marketplace with foreign settlement details, when completing the online track, then submission needs no local address and the portal shows the 48-hour active processing limit and explains pauses for applicant evidence or legal advice.
- Given 1 VAT and PAYE mandate through 2027-12-31, when the client revokes it online, then an existing session loses delegated access within 5 seconds.

### Epic E15 · Complete registry review, evidence and type rules

Close the remaining registry rules found by the second source study: identifier history, account binding, evidence review, type details and review tiers, owner notices and the senior review path.

### E15a · Keep a typed history of secondary identifiers | REG-002 | Depends on E12e

Generalise the one-to-one customs code link into pack-defined secondary identifier kinds, for example a per-type account reference, a passport or a national identity number.
- Each value is normalised, unique among active holders and never reissued once revoked or historical.
- Changes go through a maker and a checker with a reason, keep active, revoked and historical history, and never alter the TIN.
- Scoped staff can find a party by kind and value.
- A pack-enabled per-type account reference is issued on activation from a per-kind sequence, and a retry is idempotent.
- A pack display pattern groups the TIN for screens and print without changing the stored value.

Outside scope are renumbering TINs and public exposure of secondary identifiers.

- Given the pack enables a VAT account reference, when VAT activates, then 1 active reference exists and a retried activation issues no second one.
- Given a revoked passport value on party A, when party B is linked to the same value, then the link fails and A's history still shows it as revoked.
- Given display pattern `####-###-#`, when TIN `12345678` is shown, then it reads `1234-567-8`, and searches with or without dashes find the party.

### E15b · Link an existing taxpayer to a self-service account | REG-004 | Depends on E13h, E11d

Let a signed-in person bind their account to an existing individual taxpayer, for example one created by an officer or by import. Binding needs two things:
- a verified identity assertion that matches the taxpayer's identity record;
- a one-time code sent to a contact already on file, returned by the person.

A typed TIN or birth date alone never binds. Mismatch, unknown TIN, inactive status and missing data all return one identical refusal, which is rate limited and audited. Organisations bind only through a verified representative mandate. Outside scope are creating a taxpayer and changing contacts during binding.

- Given an imported active individual and a matching verified identity assertion, when the code sent to the phone on file is entered, then the account is bound and 1 binding event is recorded.
- Given a correct TIN and birth date but no verified identity assertion, when binding is attempted, then the generic refusal returns and nothing is bound.
- Given 5 failed attempts within the pack window, when a sixth arrives, then 429 returns with a retry time.

### E15c · Signal parties that share a controlling person | REG-010 | Depends on E7c, E12b

When an application names a controlling person, trustee or representative whose identity key already controls or represents other parties, record an advisory review signal that lists the shared roles for scoped reviewers. Combine it with the shared bank reference signal without changing exact reservations. Signals never block on their own and are recomputed at final review. Outside scope are automatic linking and treating shared control as proof of duplication.

- Given a new company whose sole director already directs 2 active companies, when submitted, then 1 advisory signal lists 2 related parties and approval remains possible.
- Given the director removed in a corrected revision, when re-screened, then the signal clears from the current revision and stays in history.

### E15d · Configure required evidence per party kind and action | REG-023, REG-036, REG-012 | Depends on E13o

Add a pack evidence catalogue. Each entry names:
- the action: registration, profile change by field path, bank change (with removed-account and new-account rows), closure ground or type application;
- the party kind or legal form, the channel and an optional tax type;
- the accepted evidence kinds, any one of which satisfies the entry;
- whether the entry is mandatory.

Catalogue versions are ordered numerically, validated at load and frozen on the application revision at submission. The same catalogue drives the applicant checklist and the submission check. A missing or unreadable catalogue refuses submission rather than falling back to built-in lists. Outside scope are uploading files and supervisor overrides.

- Given a company registration under catalogue version 1.9 requiring a certificate of incorporation (mandatory) and a clearance letter (optional), when submitted without the optional item, then submission succeeds and the revision records version 1.9.
- Given version 1.10 published after submission, when the same revision is checked again, then version 1.9 still applies.
- Given a company name change tied to a resolution and an amended constitution, when submitted with only the resolution, then submission is refused naming the missing kind.
- Given the checklist and the submission check for the same draft, when both run, then they list identical missing items.

### E15e · Verify, reject and replace evidence | REG-023, REG-036 | Depends on E15d

Give every stored evidence item a review state: attached, verified, rejected or superseded.
- Verification and rejection are independent officer decisions, and a rejection needs a reason.
- Replacing an item supersedes the old one and resets review on the new one.
- Items are never physically deleted.
- Approval requires every mandatory item for the revision to be verified.
- Completeness ranks a rejected item first, then a missing mandatory item, then pending review, then complete.
- Officers read content only through an authorised link that expires after a pack number of minutes.
- An optional paper-original receipt can be recorded but never blocks digital review.

Outside scope are public links and records-management holds.

- Given a verified bank letter, when the applicant replaces it, then the old item is superseded, the new one is attached and unverified, and completeness reports pending review.
- Given both required documents attached but one pending, when a checker approves, then approval fails until it is verified.
- Given a request to delete a stored item, when made by any role, then it is refused and the item is still readable to authorised officers.
- Given an issued download link used after expiry, then access is refused and the attempt is audited.

### E15f · Persist validated type-specific registration details | REG-012 | Depends on E13q

Store one details record per type registration, validated by pack rules for that type:
- income sources and category for personal income;
- category requirements for corporate income, such as a licence for extractive work, a head office country for a foreign branch, exemption evidence for a non-profit, and at least two partners for a partnership;
- headcount and pay day for payroll, where permanent plus temporary staff is at most the total and the pay day is 1 to 31.

Derive and persist the provisional, dormant and exempt flags. Refine the individual's subtype from the chosen income category. Outside scope are rate calculation and assessment.

- Given a partnership requesting corporate income tax with 1 partner, when submitted, then it fails on the partner count and no pending registration exists.
- Given a payroll request with 10 permanent and 5 temporary staff out of 12, when validated, then it fails, and with 7 temporary staff out of 17 it is saved with 1 details record.

### E15g · Version tax type details by effective date | REG-012, REG-027 | Depends on E15f

Changing a type's details creates a new dated version and closes the current one on the day before the new start. Only the current version is editable. A new version takes effect only after independent approval, and a change to the filing period always needs approval. Reads return the version in force on a given day. Outside scope are lifecycle changes and moving open periods.

- Given payroll details effective 1 January, when a headcount change from 1 June is approved, then reading 31 May returns the January version and reading 1 June returns the new one.
- Given a pending version, when its maker approves it, or when an earlier closed version is edited, then both attempts fail.

### E15h · Route type requests through pack review tiers | REG-012, REG-017, REG-025 | Depends on E13f, E13w

Let the pack declare an ordered review chain per type, for example officer review then supervisor approval for VAT. The reference default stays one independent checker.
- Pin the chain to the request at submission.
- Record each tier's decision against the pinned chain, with a distinct principal per tier.
- Let a supervisor place a pending type request on legal hold, routed to the legal queue, until advice is recorded. Notify the supervisor when advice arrives.
- The final tier performs the existing Pending to Approved transition.

Outside scope are send-back for correction and relaxing checker separation.

- Given VAT configured with officer then supervisor review, when the same principal records both tiers, then the second decision is refused.
- Given a pending VAT request on legal hold, when the supervisor approves before advice is recorded, then approval fails, and once advice is recorded it succeeds.
- Given a chain edited after submission, when the request is reviewed, then it follows the chain pinned at submission.

### E15i · Notify owners of tax-type request outcomes | REG-049, REG-012 | Depends on E1c, E4i

Queue one owner notice event through the outbox each time a type request is recorded, approved, activated, blocked, rejected or withdrawn. Each notice carries the type, the reference, the effective start and a safe reason. A replayed decision never sends a second notice. When the owner has no contact channel, record that instead of inventing one. A failed delivery never rolls back the decision. Outside scope are template wording and message gateways; E1f renders the notice once it exists.

- Given a self-service VAT request approved for a future start, when approval and activation commit and are replayed, then the owner receives exactly 1 approval notice and 1 activation notice.
- Given an owner without a contact channel, when a request is rejected, then the rejection commits and 1 undelivered-notice record names the missing contact.

### E15j · Escalate applications to a senior approver | REG-017 | Depends on E12d, E14n

Let a checker or supervisor who did not contribute to an application escalate it from Submitted or Held, with a justification of 5 to 1000 characters. Escalation adds a senior-review hold and sends the application to the office's senior queue. Only a distinct senior-approver role may decide. When the pack marks the application type as needing dual sign-off, the first senior approval is recorded as partial, and a second, different senior approver completes it. Every step goes to history. Outside scope are overrides of separation, cross-office review and bulk escalation.

- Given an application the supervisor captured, when that supervisor escalates it, then it is refused as a contributor action.
- Given a dual sign-off type, when one senior approver approves twice, then the second call is refused and the application stays held with one partial approval.
- Given two distinct senior approvers, when both approve, then exactly one taxpayer and one TIN exist.

### Epic E16 · Publish the registry's cross-module contract

### E16a · Track filing resumptions by registration | REG-041 | Depends on E3i

Key the Filing schedule projection and replay lookup by registration and month. Compare dates only with the latest resumption for that registration. Outside scope are cadence truncation and rollback safety (E14s) and dispatcher wiring (E14u).

- Given VAT registrations 101 and 102 resuming in June 2026, when Filing applies both instructions twice, then June has 2 entries, 1 per registration.
- Given VAT registration 101 resumed in July 2026 and 102 has no entries, when June resumptions arrive for 102 then 101, then Filing accepts 102 and rejects only 101 as stale.

### E16b · Standardise identifiers and duplicate rules | REG-014, REG-049, REG-044 | Depends on E1c, E4i

Define one canonical field per identifier and map every legacy field by operation. Cover `taxpayer`, `taxpayer_reference` and `target`, `registration` and `registration_reference`, `case_ref` and `case_reference`, `amendment` and `request_reference`, and `task_action` and `task_payload.action`. Specify stable business keys and duplicate rules for each operation. Include debit type in deregistration debit keys. Outside scope are dispatcher wiring (E14u) and rollback safety (E14s).

- Given 2 copies of the same task for case 301, when one uses `case_ref` and `task_action` and the other uses `case_reference` and `task_payload.action`, then both resolve to 1 business key and create 1 task.
- Given 2 debits of different types for deregistration case 302 with otherwise identical fields, when each is submitted twice, then the outbox records 2 debit events, 1 per type.

### E16c · Publish the outbound event contract | REG-014, REG-049 | Depends on E16b, E1e, E1f

Publish a versioned `api/asyncapi.yaml` beside `api/openapi.yaml`, with JSON Schemas and a short catalogue of outbox events, outbound instructions by destination and task messages. Describe logical channels without assuming a deployed broker. Check coverage in CI against subscribed types, producer actions and pack templates. Dispatcher wiring stays with E14u and rollback safety with E14s.

- Given 1 event that produces instructions for 2 destinations and 1 task message, when a contributor looks up the event, then the catalogue links all 4 messages to their schemas and channels.
- Given 1 undocumented subscribed type, 1 undocumented producer action and 1 pack template referencing an undeclared field, when CI checks the contract, then it reports all 3 gaps and fails.

### E16d · Version outbound payloads and handle legacy messages | REG-014, REG-049 | Depends on E16c

Give each new payload an explicit schema identifier and version. Define compatible changes and when a new version is required. Document each current unversioned shape as a legacy variant. Test synthetic fixtures against the real builders and receivers. Outside scope are rewriting stored messages, dispatcher wiring (E14u) and rollback safety (E14s).

- Given 1 legacy fixture and 1 version 1 payload from the builder for the same operation, when the receiver processes both, then it recognises both shapes and applies the operation once.
- Given a receiver supporting version 1, when it receives 1 version 99 payload and 1 malformed version 1 payload, then it rejects both, records distinct unknown-version and malformed-payload errors and applies 0 changes.

### E16e · Apply one recording cutoff to Registry reads | REG-020, REG-027 | Depends on E14o, E13s, R9a

Apply [ADR 0002](../docs/adr/0002-effective-dates-and-as-of-reads.md) to dated membership and effective permissions. Accept the history read's optional inclusive `recorded_at` cutoff. Resolve parent and type transitions in one snapshot and retain current access checks. Outside scope are new backdating rights.

- Given an authorised activation effective 1 March recorded at 12:00 UTC on 16 April, when reading 1 March with cutoffs on 15 April and exactly at recording, then only the second view includes the membership.
- Given activation and closure effective on the same day, when both are known, then neither membership nor permission is active that day. A caller who lost access cannot bypass it with an earlier cutoff.

### E16f · Publish a scoped registration snapshot | REG-020, REG-012, REG-027 | Depends on E16e, E16b, E13u, E15g

Publish a versioned query for authorised consumers by canonical registration ID. Return both times, parent and type revisions, effective bounds, type details, cadence and eligibility. Use the same dated facts for staff history. Exclude unrelated profile data and period generation.

- Given a detail or frequency change recorded after the cutoff, when a consumer requests that snapshot, then the previous values and revisions agree with the protected history read.
- Given an unavailable required version, when queried, then the reply distinguishes missing evidence from known inactivity. An unentitled consumer gets no facts and the refusal is audited.

### E16g · Reconcile a simulated subscriber after a correction | REG-014, REG-020, REG-049 | Depends on E16f, E16d

Carry effective dates, recording instants, source revisions and correction links on registration facts. Test snapshot recovery against the versioned contract with a local subscriber. Outside scope are real Filing periods and a broker.

- Given a change delivered during initial snapshot loading, when the subscriber applies buffered events and a retry, then it agrees with Registry and applies the change once.
- Given a missing revision followed by a backdated correction, when the subscriber detects the gap, then it withholds eligibility until a fresh scoped snapshot restores agreement.

### E16h · Require dated balance evidence for clearance | REG-039, REG-044 | Depends on E3f, E4g, E16b, E0c

Apply the [balance contract](../docs/adr/0004-ledger.md) to the local adapter and mandatory clearance checks. Bind explicit amounts and their cutoff to the registration and currency. Outside scope are postings and deciding payment-plan policy.

- Given 2 registrations of the same type, when only one has a confirmed zero at the required cutoff, then only its balance gate passes. Missing, stale or unreadable evidence blocks the other.
- Given credit of 100 with 30 reserved, when the balance is read, then the available credit is 70 and the reservation remains visible.

### E16i · Separate refund receipt from settlement | REG-044, REG-049 | Depends on E4i, E16b

Keep delivery acknowledgement separate from the simulated Accounting confirmation. Correlate settlement to the case, registration and refund request. Outside scope are paying or posting a refund.

- Given a case requiring settlement, when delivery succeeds or confirmation names another request, then the balance gate remains blocked.
- Given matching settlement evidence delivered twice, when clearance reruns, then it records 1 confirmation and sends no second refund task.

## Not in this backlog

The 16 SADC country packs, machine-learning risk scoring (the deterministic part of REG-018 is in R12), and anything outside the Taxpayer Registry module.
