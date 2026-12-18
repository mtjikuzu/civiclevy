# Roadmap: PRD v1.2 onto the build

The product reference is [PRD v1.2](prd/prd-v1.2.md) ([PDF](prd/prd-v1.2.pdf)), which defines REG-001 to REG-050.
The build contract is [the registry build pack](registry-build-pack.md) (R1 to R14) plus [ARCHITECTURE.md](../ARCHITECTURE.md).
This file maps one onto the other and defines the extended backlog (E0 to E14) that follows R14b.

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

### E7e · Collect ownership at application time | REG-005, REG-021 | Depends on E7c

Apply the direct graph checks on entity and trust applications. Distinguish profit, equity, voting and effective control, support directors, partners, shareholders, settlors, trustees, protectors and beneficiaries, and carry PEP flags to protected revisions. Classify director changes as Tier 2 and clear them on a definitive automated match. Route failed or inconclusive checks to independent review with documentary evidence. Classify beneficial ownership edits as Tier 3 and always require independent approval. Outside scope are public disclosures.

- Given a trust with a settlor controlling 25% and a protector exercising effective control, when submitted with a beneficiary holding 24.99% without control, then both qualifying people are flagged and the BODS 0.4 statements retain their distinct roles.
- Given direct shares totalling 101%, when captured before issue, then the application identifies the excess and cannot complete.

### E7f · Authorise financial intelligence graph queries | REG-005 | Depends on E7d, E7e

Expose effective ownership and BODS 0.4 JSON to the financial intelligence role under a scoped warrant or agreement. Apply the pack threshold to aggregated indirect natural-person stakes and log access. Outside scope are unrestricted graph downloads.

- Given a 60% stake in a parent holding 50% of its subsidiary, when a scoped investigator queries the subsidiary, then the graph reports 30% and flags the person at a 25% threshold.
- Given the same 2 links outside the warrant, when queried, then no relationship is returned and the refusal is recorded.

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

- Given 1 active registration, when the owner downloads its PDF, then the readable serial and the scanned QR link identify the same signed credential.
- Given an earlier PDF after replacement, when its text link is followed, then the old serial shows revoked and the replacement remains current.

### E9e · Support offline QR verification | REG-048 | Depends on E9d

Provide a local verification bundle indexed by the scanned link and a verifier using the pinned issuer key. Report proof and last known status separately from live status. Outside scope are scanner hardware and claiming offline data is current.

- Given 1 registration PDF and its cached bundle, when the QR is scanned offline, then the signature verifies and the status timestamp is shown.
- Given the same serial revoked after download, when connectivity returns, then the signature still verifies but the live bit reports revoked.

### E9f · Issue verifiable closure documents | REG-045, REG-048 | Depends on E9d, E4g

Process taxpayer and single-type closure requests into accessible signed deregistration certificates and notices using the common PDF, QR and status pipeline. Limit revocation to the closed scope. Outside scope are reopening a terminal registration and printing services.

- Given 2 active types, when VAT alone closes, then its old serial fails immediately and its signed closure document scans while the other type stays valid.
- Given a taxpayer closed on 18 June, when the notice and certificate requests replay, then each document keeps 1 serial and both accessible PDFs show 18 June.

### Epic E10 · Special taxpayers and filing frequency

### E10a · Apply dated accreditation and exemptions | REG-007 | Depends on E2e

Store accreditation, validity dates and exemption scope for diplomats, missions, public international organisations and exempt bodies. Apply pack exemptions to the filing signal and monitor expiry daily. Outside scope are determining treaty rights and generating returns.

- Given a verified mission exempt from income tax from 1 May until 1 August, when approved on 1 May, then the profile shows both dates and the ordinary income tax filing signal is suppressed.
- Given no renewal by 1 August, when the daily job runs twice, then the exemption is suspended and 1 officer review task exists.

### E10b · Issue and revoke refund certificates | REG-029, REG-048 | Depends on E10a, E9d

Issue and renew signed VAT refund certificates for accredited diplomats, missions and international organisations. Record serial, dates, authorised signatories and pack ceilings. Expose validity to the simulated Refunds recipient and revoke on loss of accreditation. Outside scope are refund claims and payments.

- Given a valid mission with 2 authorised signatories, when its certificate is approved for 1 April through 30 June, then Refunds sees an active serial on 30 June and an expired one on 1 July.
- Given a renewed certificate, when accreditation is revoked on 15 May, then that serial is revoked immediately and its predecessor remains invalid.

### E10c · Record business succession | REG-030 | Depends on E4d

Capture the predecessor TIN, name, type reference, transaction date, value and succession kind. Check the predecessor and signal outstanding debt to Compliance. On approved merger retain a permanent link to a distinct active successor. Outside scope are transferring balances and combining duplicate registrations.

- Given a going concern purchased on 1 May and a predecessor with unpaid debt, when the acquisition is recorded, then the validated predecessor links to the buyer and Compliance receives 1 alert.
- Given 2 active companies, when the merger into the second is independently approved, then the first becomes Merged, its successor link cannot change and the second keeps its TIN.

### E10d · Escalate filing frequency exceptions | REG-028 | Depends on E0b, E1c

Evaluate a pack guard on a proposed VAT frequency change. Route a gated supervisor recommendation to the statutory approver and send the approved frequency to Filing from the first eligible unopened period. Outside scope are changing open periods and filing returns.

- Given a quarterly VAT schedule and a gated monthly request, when the supervisor recommends it, then it enters the commissioner queue and quarterly filing remains in effect.
- Given June already open and July unopened, when the commissioner approves a 1 July start, then Filing receives 1 monthly schedule change from July and June stays unchanged.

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

### E11d · Import validated migration rows once | REG-022, REG-011 | Depends on E11c, E6b

Reuse the preview checks at import time through the API and command line. Track source and row keys across retries, preserve existing TIN assignments and route incomplete historical identities to quarantine. Outside scope are overwriting live profiles and resolving conflicts automatically.

- Given 5 eligible rows and an interruption after 2 commits, when the same batch resumes, then 5 distinct records exist and the first 2 retain their identifiers.
- Given 1 incomplete historical identity and 1 TIN claimed since preview, when imported, then the first stays quarantined, the second reports a conflict and neither becomes active.

### E11e · Refresh entity metadata on request | REG-008 | Depends on E11a

Offer an optional local directory adapter for GLEIF Level 1 and 2 refresh on a checksum-valid LEI. Validate two-letter ISO residency codes and financial institution, active NFE and passive NFE classifications. Outside scope are live directory calls and overwriting reviewed links on failure.

- Given 1 valid 20-character LEI with refresh enabled, when saved, then the entity and parent snapshots link to that identifier.
- Given 2 active residencies, when refresh is disabled or unavailable, then both valid pairs still export and an invalid country or classification fails validation.

### E11f · Export gender and age bands | REG-022 | Depends on E11b

Complete both aggregate interfaces with gender and age bands, including unknowns, and a single diagnostic command or API call. Apply the same anonymity policy across all breakdowns. Outside scope are releasing individual demographics and grading assessments.

- Given 8 active, 1 dormant and 1 deregistered taxpayer, when both exports run, then totals reconcile across gender and age bands without names, birth dates or TINs.
- Given 2 quarantined rows, when the diagnostic runs with the same 10 verified taxpayers, then the active ratio stays 8 of 10.

### Epic E13 · Complete registration and obligation rules

### E13a · Expose the subtype schema at opening | REG-003, REG-007, REG-034 | Depends on E12a, E2c, E10a

Return only applicable required fields when opening or resuming each configured subtype, including statutory charities and non-profits. Require a recorded Foreign Affairs accreditation number for accredited diplomatic profiles. Share the submission rules, remove conflicting generic checks and bind the immutable-form matrix to the new subtypes. Outside scope are new party kinds and replacing the TIN.

- Given a trust and a private company, when opened, then only the trust requires trustee and beneficiary and only the company requires incorporation number and year end.
- Given 1 embassy and 1 statutory charity, when their forms open, then only the embassy requires a diplomatic accreditation number and each retains its applicable exemption scope.
- Given 1 mission, diplomat, trust, public body or international organisation, when a forbidden move to company or natural person is attempted, then ERR_IMMUTABLE_LEGAL_FORM_TRANSITION or its typed equivalent requires closure and fresh registration.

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

- Given 1 held application matching 2 taxpayers, when the independent controller opens it, then both appear alongside the applicant with each conflict highlighted.
- Given 1 advisory score of 90 between 80 and 95, when the supervisor opens review, then the contributing field scores appear side by side without a blocking flag.

### E13e · Sign duplicate dispositions | REG-017, REG-024 | Depends on E13d

Bind each controller disposition to the revision and actor with a verifiable signature. Require reasons, attach final distinct clearance to supervisor review, route confirmed duplicates to independent rejection or a separately approved link to the existing record and retain requests for evidence. Outside scope are combining separate legal persons and bypassing a reservation.

- Given 1 remaining match, when the controller signs a justified distinct decision, then supervisor review opens with the signed clearance and a changed reason fails verification.
- Given 1 confirmed duplicate, when the controller recommends rejection, then the controller cannot approve their own decision and an independent rejection or merge records the reason without issuing another TIN.

### E13f · Bind legal advice to the dossier | REG-025 | Depends on E12d

Preserve the questions, written opinion, attachment digests and legal officer identity as immutable evidence through resubmission and final approval. Resume processing once the opinion is complete and any requested applicant evidence has arrived. Record active time and time on hold separately. Only active time counts towards the 48-hour digital VAT limit. Outside scope are legal research and waiving other holds.

- Given 1 pending referral, when the officer returns an opinion without required attachments, then the clock remains paused and approval stays blocked.
- Given 2 hours of work and 3 on hold, when the complete opinion returns and registration finishes, then the supervisor is notified and the taxpayer dossier retains the immutable opinion and both durations.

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

- Given 1 officer saving a partial multi-page business application with 2 scans, when a new session resumes by reference, then every saved field and both verified digests remain.
- Given 1 changed power of attorney attachment, when a walk-in submission is checked, then the digest mismatch blocks use as proof.

### E13p · Issue one acknowledgement receipt | REG-023 | Depends on E13o, E9a

Bind a signed receipt to the first committed submission, including held applications. Return the same original on transport replay and record every explicit reprint with a DUPLICATE COPY watermark. Outside scope are physical printers and replacing the registration certificate.

- Given 2 concurrent submissions of 1 draft, when committed, then exactly 1 original verifies against the submitted revision and altered content fails verification.
- Given 1 issued receipt, when printed again, then the output reads DUPLICATE COPY and history records who requested the copy.

### E13q · Generalise tax type policies | REG-012 | Depends on E12a, E13k, E4g

Extend validated pack definitions and eligibility across corporate and personal income, VAT or GST, payroll and withholding, excise, presumptive or turnover, environmental or carbon and customs types. Persist provisional flags and reuse the existing change and closure workflows for each. Outside scope are rate calculation and tax assessment.

- Given 1 company and 1 individual, when evaluated for their respective income types, then each receives the applicable eligibility and provisional flag.
- Given a pack enabling turnover and carbon accounts, when 2 eligible registrations are approved and 1 is later amended and closed, then the sibling stays active under the same TIN.

### E13r · Assign optional sub-account numbers | REG-012, REG-030, REG-031 | Depends on E13q, E7a, E10f

Issue stable unique FINs where configured. Allow branch payroll and VAT accounts under a master TIN, retain historical references and resolve predecessor FINs on succession. Outside scope are separate branch TINs and payroll calculation.

- Given 25 branches under 1 TIN, when 2 outlets request separate payroll accounts, then each has a distinct FIN and the parent TIN is unchanged.
- Given 1 going concern with a VAT FIN, when ownership changes, then succession keeps that predecessor FIN even after closure.

### E13s · Enforce income starts and backdating limits | REG-012, REG-027 | Depends on E13q, E6e, E13o

Support pack-selected commencement or approval for income tax and bound ordinary backdating by type. Require evidenced supervisor or commissioner authority for exceptions and preserve approved compulsory starts. Send the fiscal start to simulated Filing. Outside scope are recalculating assessments and waiving liability.

- Given 1 historical commencement within the ceiling, when CIT activates under the commencement rule, then Filing receives the commencement fiscal year and the approval rule instead starts at approval.
- Given a date 1 day beyond the ceiling, when requested without and with authorised override, then only the evidenced exception succeeds and its approver is recorded.

### E13t · Apply VAT calendar start rules | REG-012, REG-027 | Depends on E13s

Calculate the first day of the first or second calendar month after approval for VAT and GST. Reject unauthorised earlier starts, retain a proven force date and reuse scheduled activation. Outside scope are changing historical assessments and redefining voluntary thresholds.

- Given VAT approved 18 June, when the next-month rule applies, then the start defaults to 1 July and 30 June is rejected without authority.
- Given the same approval under the second-month rule, when evaluated, then the ordinary start is 1 August and a compulsory order effective 1 April keeps 1 April.

### E13u · Calculate filing cadences by type | REG-012, REG-027, REG-028 | Depends on E13t, E10e

Derive monthly, every two months, quarterly, semi-annual, annual and non-regular or occasional schedules from the pack at activation. Persist the first period and respect approved exceptions. Make period bounds reusable for closure. Outside scope are filing returns and moving opened periods.

- Given VAT starting 1 July, when the monthly policy applies, then the first period starts 1 July and a full year has 12 periods.
- Given a taxpayer starting a full fiscal year, when each remaining cadence is selected, then scheduled counts are 6, 4, 2 and 1 respectively and occasional filing creates no recurring periods.

### E13v · Activate mandatory types on approval | REG-012, REG-006 | Depends on E13u, E13k, E10a, E1d

Evaluate the subtype matrix in the taxpayer approval transaction. Create and activate mandatory accounts with their statutory start, frequency and provisional flags, scheduling future starts without duplicate elective requests. Apply special exemptions and scope. Emit one activation event per effective type to Filing. Outside scope are adding unrequested voluntary accounts and generating returns.

- Given 1 newly approved company with 2 immediately mandatory types, when approval commits twice, then 2 active accounts with calculated frequencies produce 2 distinct Filing activations.
- Given 1 digital-only supplier, when the general company matrix would add CIT and PAYE, then only simplified VAT activates.

### E13w · Require voluntary VAT evidence | REG-012 | Depends on E13t, E13o

Apply pack documentary guards to below-compulsory VAT elections on both onboarding and later requests. Check current evidence before independent approval. Outside scope are changing threshold amounts and compulsory orders.

- Given turnover of 100,000 below the 500,000 compulsory threshold, when voluntary VAT is elected without required proof, then supervisor approval is blocked.
- Given the same election with valid evidence, when independently approved on 18 June, then the next-month rule starts VAT on 1 July.

### E13x · Combine segmentation facts | REG-013 | Depends on E5a, E2g

Evaluate declared or assessed turnover, assets, tax paid, employee count and strategic ISIC sectors together under pack rules. Retain the decisive facts and reasons across all size and high-wealth bands. Outside scope are estimating missing assessments and moving the home office.

- Given declared turnover below 10,000,000 and an assessment at that large threshold, when reassessed, then the large classification records the decisive assessment.
- Given 2 otherwise equal taxpayers differing in headcount and tax paid, when a configured rule distinguishes them, then both results explain the relevant facts and thresholds.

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

### E14c · Require a site visit and alert both recipients | REG-018 | Depends on E14b

Block high-risk approval pending verified site evidence. Deliver distinct idempotent alerts to simulated Compliance and Customs at assessment, including pre-TIN cases. Outside scope are conducting visits and accepting the visit as final approval.

- Given 1 shared bank and a director linked to 2 liquidated debtors, when a VAT application scores HIGH, then both recipients receive 1 alert and approval waits for the visit.
- Given 1 completed site visit, when evidence is verified and the assessment retried, then independent review can proceed without repeating either alert.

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

- Given 1 regional officer sharing an office with a large taxpayer but lacking large-segment scope, when reading or modifying the dossier, then both attempts are denied and logged.
- Given 1 completed move from A to B, when an officer limited to A searches, then the old dossier no longer appears.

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

## Not in this backlog

The 16 SADC country packs, machine-learning risk scoring (the deterministic part of REG-018 is in R12), and anything outside the Taxpayer Registry module.
