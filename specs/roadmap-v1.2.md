# Roadmap: PRD v1.2 onto the build

The product reference is [PRD v1.2](prd/prd-v1.2.md) ([PDF](prd/prd-v1.2.pdf)), which defines REG-001 to REG-050.
The build contract is [the registry build pack](registry-build-pack.md) (R1 to R14) plus [ARCHITECTURE.md](../ARCHITECTURE.md).
This file maps one onto the other and defines the extended backlog (E0 to E12) that follows R14b.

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

## R1 to R14 coverage

| Build item | PRD requirements |
| --- | --- |
| R1 foundation | infrastructure for all |
| R2 country pack | core and pack separation (sections 1.4, 7.1), partly |
| R3 parties and self-service | REG-003, REG-015 (part) |
| R4 permanent TIN | REG-001, REG-002 |
| R5 duplicate prevention | REG-010, feeds REG-024 |
| R6 registration decisions | REG-017 (maker-checker part), REG-024, REG-025 (part) |
| R7 tax-type registration | REG-012, REG-027 |
| R8 segmentation | REG-013 |
| R9 lifecycle | REG-038 to REG-045 (states and dormancy) |
| R10 light traders | REG-006 (part) |
| R11 third-party validation | REG-004, REG-009 |
| R12 joint risk and customs | REG-018, REG-050 (part) |
| R13 audit and access | REG-017, REG-020 (part) |
| R14 public contract and proof | REG-019, OpenAPI contract (section 8.1, part) |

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

Let an independent duplicate reviewer send a case back for evidence through the existing correction path. Let a supervisor instead refer legal questions to a legal officer, pausing the processing clock until a written opinion and evidence are attached. Outside scope are automatic approval and clearing unrelated holds.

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

## Not in this backlog

The 16 SADC country packs, machine-learning risk scoring (the deterministic part of REG-018 is in R12), and anything outside the Taxpayer Registry module.
