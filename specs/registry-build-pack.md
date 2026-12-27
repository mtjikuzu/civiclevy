# CivicLevy | Registry build pack

**Planning edition · 15 December 2026 · Republic of Example**

Build a registry that can answer three questions about one party. Who has been verified? Which activities may they undertake today? What evidence supports that answer? A permanent TIN doubles as the Trader ID. A time-limited customs pass covers a party without a TIN. Neither identifier alone confers permission to trade.

This is a requirements study of OpenTax and a proposed event design. The source audit found useful registration, review, history and activation flows. The biggest gaps for this brief are consistent identity across borders, automatic dormancy, mandatory verification holds and a joint risk signal before first trade. Build the rules below in fresh work during the event. Give the builder sections 1 to 7 only. Keep the evidence appendix private.

**Scope.** One service, one country pack at a time, a database and a documented HTTP interface. The self-service journey uses the same signed-in identity to register, pick types, follow decisions and amend a profile. Exercise it from the API documentation and journeys. Staff use separately authorised operations. The only web page in scope is the OpenAPI page. Use synthetic parties and local simulations throughout. The VAT stretch and the registry stretch (S1 to S6) start only after all fourteen capabilities pass. S1a may instead be swapped into the R4 night.

## 1. Domain model and field dictionary

### Terms

TIN means taxpayer identification number. VAT is value added tax. PAYE is employer withholding on pay. SME means small or medium enterprise and HNWI means high net worth individual. WCO and ATAF refer to the World Customs Organization and African Tax Administration Forum. MoU means memorandum of understanding. The applicant or capturing officer is the maker. The checker is a different authorised reviewer.

### How to read the dictionary

Each row marks every field it names. **O** means OpenTax-derived behaviour or data. **T** means an addition for the owner's WCO/ATAF target or a new design control to deliver it. **P** means the country pack supplies the vocabulary, format or rule. The mark identifies primary origin. Validation below is the proposed target, even on O fields. Section 4 is the dictionary for P settings. Standards identify concepts and coding systems only.

Required means present by submission unless a later event is named. A draft may omit details. Validate supplied values even on drafts. Reject blank required text after trimming, control characters, impossible dates, unknown codes and fields for the wrong subtype. Preserve spelling and leading zeros. Unless specified, text is Unicode up to 160 characters, codes up to 40, reasons up to 500. A reference is an opaque, stable identifier of an existing record of the stated kind. A date is a calendar day in the pack zone. An instant is server time in UTC. Money is a decimal in pack units, up to 14 whole digits and the configured number of fractional digits, nonnegative except for signed net VAT. Reject excess precision. A count is a nonnegative integer. A flag is an explicit yes or no.

### Ownership and cardinality

One verified principal owns each self-service application before issue. The party is the identity subject. One application holds one proposed party snapshot per revision. Only completion establishes a live party or replaces its current snapshot. One party has one subtype, one primary identity, one current profile, many past versions, at most one permanent taxpayer record and at most one usable temporary pass. Retain expired passes. A conversion targets the same party. A registered taxpayer may have many tax registrations over time. Each registration belongs to one taxpayer and one type. Each application revision may have many checks, possible matches and decisions. Every transition has history.

| Record and fields | Origin | Type and requirement | Meaning and validation |
|---|---|---|---|
| Every stored record · record reference | O | Reference, required on creation | Unique and immutable within its kind. Never use it as proof of ownership. |
| Every versioned record · revision | T | Integer, required | Starts at one and increases on content changes. A decision names the exact submitted revision. State changes preserve that content revision and compare the expected prior state. |
| Every rule-dependent record · pack version | P | Code, required | Identifies one immutable policy edition for replay. |
| Principal · subject reference | O | Reference, required | Verified actor identity, stable across role changes. |
| Principal · roles, allowed offices | P | Sets of codes, required | Effective duties and scope from trusted identity context. No staff offices for self-service. |
| Principal · active office | O | Code, staff only | Must be one of the allowed offices. |
| Party · kind | O | Choice, required | Individual or organisation. Immutable after creation. |
| Party · owner | O | Principal reference, required for self-service | Bound through the original verified submission. Staff-assisted creation confers no personal ownership on staff. |
| Party · office | P | Code, required | Serving office assigned from the pack. Preserve through conversion. |
| Party · residence status | O | Choice, required | Resident or non-resident. Separate from nationality and incorporation. |
| Party · residence country | P | Country code, required | Home for resident, different for non-resident in the demo. ISO 3166-1 alpha-2 mapping. |
| Individual · given names, family name | O | Text, both required in demo | Official name parts in pack order. Derive display name by joining once with a space. |
| Individual · birth date | O | Date, required | On or before today. Match with civil evidence. |
| Individual · nationality | P | Country code, optional | ISO 3166-1 alpha-2 where assigned. Never infer residence. |
| Individual · document kind, issuing country | P | Two codes, required | Allowed pair from identity catalogue. Issuer maps to ISO 3166-1. |
| Individual · document number | O | Text, required | Validate and compare within kind and issuer. Retain as protected identity evidence. |
| Individual · document expiry | T | Date, required for passport | Valid through the stated day. Must cover pass validity. |
| Organisation · registered name, trading name | O | Text, first required, second optional | Official display name and separate business alias. |
| Organisation · legal form | P | Code, required | Allowed in incorporation jurisdiction. Optional ISO 20275 entity legal form crosswalk. |
| Organisation · incorporation country | P | Country code, required | Company number issuer for demo. ISO 3166-1 mapping. |
| Organisation · company number, incorporation date | O | Text and date, both required | Issuer-specific number. Date no later than today. |
| Identity · evidence reference | T | Text, required | Synthetic proof token of the required kind, unique to the evidence instance. No scans. |
| Address · use | O | Choice, required | One physical address and optionally one postal address per snapshot. UN/CEFACT trade party and address. |
| Address · first line, second line, locality | O | Text, first and locality required, second optional | Street or delivery details and city or town. UN/CEFACT trade address lines and city. |
| Address · region, postal code, country | P | Codes or text | Country always required, other two per format. ISO 3166-1 country and ISO 3166-2 subdivision where mapped. UN/CEFACT postcode. |
| Contact · email, phone | O | Text, at least one required | One primary contact. One at sign with nonempty parts and no spaces, or pack phone format. UN/CEFACT communication channels. |
| Contact · language | P | Code, required | Supported language, defaults to pack default. |
| Profile · economic activity | T | Flag, required | Always yes for an organisation. Enables trading individual classification. |
| Profile · primary sector | P | Code, required for economic activity | One enabled ISIC Rev.4 class or local equivalent with explicit crosswalk. |
| Profile · annual turnover, employee count | O | Money and count, required for full registration | Estimated next twelve months of sales and current headcount. Zero allowed. Omit both on light path. |
| Profile · import intent, export intent | T | Two flags, required | Planned trading roles. At least one for customs. |
| Profile · expected refund | T | Money, required on full path | Largest expected single VAT credit in next twelve months, zero for none. No claim is created. |
| Profile · declared net assets, informal activity | T | Money and flag, optional for economically active individuals, assets also optional for other individuals | Inputs for special service groups. Missing assets mean unknown. |
| Profile · bank reference | T | Protected text, conditional | Synthetic account token required for positive expected refund. Optional otherwise on full path. Never accept credentials. |

### Applications, review and active records

| Record and fields | Origin | Type and requirement | Meaning and validation |
|---|---|---|---|
| Application · purpose | T | Choice, required | Full, light, conversion or profile amendment. |
| Application · subject party | O | Party reference, required on amendment or conversion and after completion | Must belong to applicant or lie within staff scope. |
| Application · owner | O | Principal reference, self-service only | Set from verified identity on first save. Keep unchanged through resubmissions. |
| Application · source, maker, office, created at | O | Channel, principal reference, office code and instant, all required | Self-service or assisted, original author and routed office, server assigned. |
| Application · contributors | T | Set of principal references, required | All authors, editors and submitters across revisions, including original maker. |
| Application · proposed profile | O | Snapshot, required | Subtype, evidence, address, contact and activity data above. Preserve submitted versions. |
| Application · selections | O | List of type choices, optional | Unique enabled types with requested start and voluntary election as applicable. Empty allowed for full identity alone. |
| Application · pass reason | T | Choice, light only | Non-resident or occasional trade. Must match eligibility. |
| Application · state, submitted at, completed at | O | Choice and two instants | State always required, times required at named steps. See section 2. |
| Application · holds | T | Set of reason codes, required | Empty unless held. Keep separate unresolved causes for the current revision. |
| Application · prior party revision | T | Positive integer, amendment or conversion only | Detect superseded profile before applying changes. |
| Match · application, revision, candidate | O | References and integer, required | Candidate is another application or party. Internal access only. |
| Match · criterion, resolution, reviewer, reason | O | Choices, principal and text | Criterion required. Starts unresolved. A cleared or confirmed match needs reviewer and reason. |
| Check · application, revision, provider, attempt | O | Reference, integer, code and positive count, required | Unique per provider attempt, cycle and revision. |
| Check · cycle, next retry | T | Positive integer and instant | Cycle starts at one, increments on authorised restart and scopes attempt numbers. Retry time required only while scheduled. |
| Check · outcome, attempted at, reason | O | Choice, instant and code | First two required. Non-match, outage and blocked checks need reason. No raw response. |
| Check · evidence token, basis reference | T | Text and reference | Provider receipt on a match. Authorised basis required for any dispatch. |
| Decision · target, revision, action, actor, time, reason | O | Reference, integer, choice, principal, instant, text | All required except reason optional for ordinary approval. Link to application, type or status request. |
| Taxpayer · party, TIN, registered on, status | O | Reference, text, date and choice, required at full completion | One per party. Unique permanent TIN. Never reassigned. |
| Taxpayer · last qualifying activity | T | Date, required | Starts on registration and moves forward only for listed events. |
| Trader · Trader ID | T | Derived text, required for exchange | Permanent TIN if issued, otherwise current pass identifier. Expose validity separately. |
| Temporary pass · party, identifier, reason, starts, ends, state | T | Reference, text, choice, two dates and choice, all required | Unique temporary value, inclusive start, exclusive end. Live, expired, revoked or converted. |
| Temporary pass · successor | T | Taxpayer reference, required on conversion | Links history to permanent record. Never allows authenticating with an old pass. |
| Type registration · taxpayer, type, state, requested start, requester, requested at | O | Reference, code, choice, date, principal and instant, required | One request per selected type. Carry maker history from originating application. |
| Type registration · voluntary | P | Flag, required for below-threshold VAT | Explicit election if allowed. |
| Type registration · effective start, effective end | O | Dates | Start required at approval. End optional until closure, exclusive and no earlier than start. |
| Type registration · frequency, first period start | P | Code and date, required on VAT activation | Govern the filing stretch only. |
| Status request · target, previous state, proposed state, reason, maker, decision state | O | Reference, choices, text and principal, required | Target is taxpayer, pass or type. Pending, approved or rejected. Snapshot target revision. |
| Status request · supporting reference, event date | T | Text and date | Required for death, cessation, reactivation, liquidation or merger. Event date cannot be in the future. |
| Status request · successor | T | Taxpayer reference, merger stretch only | Snapshot of the proposed successor, rechecked at decision. |
| Segment · taxpayer, size, assessed at | O | Reference, code and instant, required | One current result per full profile. Keep earlier results. |
| Segment · service group, reasons, input revision | T | Code, nonempty code list and integer, required | Explain size and routing from the stored profile version. |
| Sharing basis · kind, instrument reference, recipient, purpose, allowed fields, valid from, valid until, enabled | P | Codes, text, set of field names, two dates and flag, all required | Law or memorandum of understanding. Exactly one applicable basis per recipient and purpose in demo. End exclusive. |
| Party · first import intent date | T | Date, required once import intent is approved | Earliest approved declaration, preserved across conversion and later edits. |
| Risk assessment · subject, revision, assessed at, band, reasons | O | Reference, integer, instant, choice and code list, required | Standard or review. Reasons can be empty only for standard. |
| Exchange event · subject, revision, destination, purpose, event kind, created at, delivery state, attempts | T | Reference, integer, codes, instant, choice and count, required | Unique for subject, revision, kind and destination. Pending, withheld, retry due or acknowledged. |
| Exchange event · basis, receipt, next attempt | T | Reference, text, instant | Basis on dispatch, receipt on acknowledgement, time on retry. |
| History · target, action, actor, office, recorded at, outcome | O | Reference, codes, principal and instant, required | One entry per mutation or access. System and self-service have explicit channel and office context. Use opaque attempted target on denial. |
| History · previous state, next state, effective date, changed fields, reason | O | Choices, date, field list and text | States and date for transitions, changed names for edits, reason for exceptional actions. First state has no predecessor. |
| History · purpose, basis reference | T | Code and reference | Purpose required for reads and exchanges. Identify the applicable authority for authorised sharing. |
| History · channel, correlation reference, target revision | T | Code, reference and integer | First two required. Revision when known. Link to protected versions without copying sensitive values. |
| Command receipt · actor, operation, retry key, content fingerprint, result reference | T | Principal, code, two opaque texts and reference | Required for successful writes. Same actor, operation and key identify one command. |

### VAT stretch only

| Record and fields | Origin | Type and requirement | Meaning and validation |
|---|---|---|---|
| Obligation · taxpayer, VAT registration, period start, period end, due day, state | O | Two references, three dates and choice, required | Unique taxpayer, VAT and period. Inclusive period dates. Open, held for review or fulfilled. |
| Return · obligation, filer, submitted at, form edition | O | Two references, instant and code, required | One original per obligation. Server supplies time. |
| Return · nil, taxable sales, output VAT, deductible input VAT, net VAT | O | Flag and four amounts, required | Sales exclude VAT. Server derives output and signed net. Nil requires explicit zero inputs. |
| Return · declaration | T | Flag, required | Submitter confirms accuracy. Store the accepted content unchanged. |

### Registry stretch only

| Record and fields | Origin | Type and requirement | Meaning and validation |
|---|---|---|---|
| Mandate · client, representative, kind, actions, tax types, valid from, valid until, state | O | Two taxpayer references, code, two code sets, two dates and choice, all required except tax types | Client and representative are different active full taxpayers. Kind and actions come from the pack catalogue. An empty tax-type set means every enabled type the actions apply to. Until is exclusive and at most the pack maximum after start. States are Offered, Accepted, Declined, Withdrawn, Revoked, Renounced, Expired and Ended. |
| Mandate · granted by, granted at, accepted at, ended by, ended at, end reason, licence reference | T | Principal, three instants, principal, code, text | The grantor is the client's owner. Acceptance comes from the representative's owner. End fields are set on every terminal state, and revocation and renunciation require a reason. The licence reference follows the kind's format. |
| History · on-behalf party, mandate | T | Party and mandate references | Required on every action taken under a mandate, with the representative's principal as actor. |
| Controlling person · organisation, role, given names, family name, birth date, nationality | O | Party reference, choice, text, text, date and country code, all required except nationality | Beneficial owner or senior managing official, natural persons only. Part of the organisation's profile snapshot and revision. |
| Controlling person · identity key | P | TIN, or document kind, issuer and number | Exactly one of the two. Normalised like party identity and unique within one list. |
| Controlling person · ownership percentage, control basis, starts, ends | T | Decimal, choice and two dates | The percentage runs from 0 to 100 with two places and is required when the basis is ownership. The basis is ownership, voting rights or other control. Start is no later than today, and end is exclusive and optional. |
| Controlling person · fallback reason | T | Text, senior managing official only | Required when no beneficial owner meets the threshold. |
| Taxpayer · successor | T | Taxpayer reference, required on Merged | A permanent link to a different organisation taxpayer. Predecessors are derived from it, never stored twice. |
| Status request · successor | T | Taxpayer reference, merger only | Snapshot of the proposed successor, rechecked at decision. |
| Public lookup · TIN, answered at, consultation reference, outcome | T | Text, instant, reference and choice | Stored as an anonymous audit read. Outcome is active, not active, invalid, limited or withheld. |

## 2. State machines

Only the transitions listed here are allowed. Every write checks authority, expected revision, current state and effective rules in the same commit as the change and history. A refused command leaves business state unchanged. Check an authorised retry receipt before comparing the expected state. Replaying a successful command with the same content returns its original result after authorisation. A reused key with different content or a stale revision yields a conflict. Never let a caller supply trusted timestamps, decisions or a final state.

### A. Registration application

| From | To | Who and guard | Effect |
|---|---|---|---|
| None | Draft | Signed-in applicant or office maker with scope | Assign owner or office, record author, run entry checks on supplied keys. |
| Draft | Draft | Owner or scoped maker with current version | Save valid changes, add contributor and renew candidate checks. |
| Draft | Submitted | Owner or maker submits complete evidence with no blocks | Freeze revision and pack. Reserve exact keys. Begin required checks. |
| Submitted | Held | Service finds unresolved possible match, incomplete verification or denied validation exchange | Record every cause. A pending check blocks approval even during a race. |
| Held | Submitted | Service after all current causes clear | Recheck duplicates. A checker may dismiss a possible match with evidence but cannot waive a required check. |
| Submitted or Held | Returned | Independent checker requests specific corrections | Require reason, keep history and identity reservation. |
| Returned | Draft | Owner or maker starts revision | Invalidate earlier clearances. Exchange any changed identity reservation atomically on resubmission. |
| Submitted or Held | Rejected | Independent checker gives reason, including confirmed duplication | Freeze decision. Release pending reservation, keep rejected identity searchable internally. |
| Rejected | Draft on a new revision | Same owner or scoped maker corrects data with reason | Preserve rejected revision and contributors. Exclude only this lineage from prior-rejection screening. Rerun all checks. |
| Draft, Returned, Held or Submitted | Cancelled | Owner or scoped maker withdraws with reason, or service cancels unfinished amendments on confirmed death | Release pending reservation, retain record. |
| Submitted | Approved | Independent checker, correct office, unchanged evidence, unique identity, current positive checks and no holds | Record binding decision for frozen revision. |
| Approved | Completed | Service only, in same transaction as approval | Full issues TIN and activates taxpayer. Light issues pass. Conversion retires pass and activates same party. Amendment replaces current profile. Record segment where applicable, requested types and risk outcome. |

Approval and completion are distinct history events in one atomic operation. On failure leave the prior review state and issue nothing. Completed and Cancelled are terminal. A confirmed exact match with an existing party cannot be cleared by resubmitting unchanged details. A profile amendment uses the same workflow without reissuing identity or reapplying type selections. Only contact, address and economic details, and with the S4 stretch an organisation's controlling persons, can change in this edition. Reject amendments that invalidate an open or current type. Identifying details require a separate future process.

### B. Taxpayer and pass

For manual changes, a scoped maker submits a reasoned status request against the current version. Only one may be pending per target. A different scoped checker approves or rejects with a reason. Rejection leaves status intact. Approval takes effect today and records the effective date separately from any evidence date. Recheck all guards on decision. A stale pending request can be rejected and replaced. System transitions require a named service identity.

| From | To | Authority and guards | Effect |
|---|---|---|---|
| None | Active | Service completes full registration or conversion | Set registration and activity dates to today. |
| Active | Dormant | Scheduler reaches inactivity boundary, no pending status request | Flag for review. Keep history and types. |
| Active or Dormant | Suspended | Maker and checker, recorded grounds | Stop use of taxpayer permissions, keep records. |
| Dormant or Suspended | Active | Maker and checker, fresh proof of activity or resolved suspension and verified identity | Reset activity date. Restore only independently valid types. |
| Active, Dormant or Suspended | Deregistered | Maker and checker, cessation evidence, no unresolved local applications, type requests or open obligations | Close all types, archive the profile and reserve TIN permanently. |
| Active, Dormant or Suspended | Deceased | Maker and checker, individual only, confirmed death evidence and date on or after birth | Archive, close types and cancel pending work with reason. Preserve earlier obligations as history for review. |
| Active, Dormant or Suspended | Liquidated (stretch) | Maker and checker, organisation only, liquidation evidence and an event date on or after incorporation | Archive, close types and cancel pending work with reason. Preserve earlier obligations as history for review. Reserve the TIN permanently. |
| Active, Dormant or Suspended | Merged (stretch) | Maker and checker, organisation only, merger evidence, an event date on or after incorporation, and a successor that is a different active full organisation taxpayer | The same effects as Liquidated, plus a permanent successor link recorded on both histories. The successor's status, types and obligations are unchanged. |

Deregistered and Deceased are terminal, and so are the stretch states Liquidated and Merged, which apply only to organisations and end every mandate the party holds. No physical deletion. For every non-active status refuse new tax registrations, activation, ordinary amendments, filing and a positive customs eligibility reply. Allow scoped status and history reads. Dormancy and suspension act as a parent restriction, without rewriting the independent status of every child. Service eligibility always combines the parent, type and date.

A pass starts Live at light completion. At its exclusive end it is Expired even before the daily job records that change. An authorised checker can revoke a live pass on a separate maker's documented request. Conversion changes a live or expired pass to Converted after full checks. Revoked and Converted are terminal for this edition. No direct renewal. A pass never enters the taxpayer lifecycle.

### C. Tax-type registration

| From | To | Who and guard |
|---|---|---|
| None | Pending | Owner or maker requests for an active taxpayer, or service carries a validated selection from full completion. No competing type. |
| Pending | Cancelled | Requester withdraws with reason, or service closes pending work on death. |
| Pending | Rejected | Independent checker gives reason. A corrected application is a new linked request. |
| Pending | Approved | Independent checker confirms eligibility and dates for active taxpayer. |
| Approved | Active | Service completes on or after start, rechecks eligibility, parent and conflicts, records activation once. |
| Approved | Cancelled | Maker and checker withdraw before activation with reason, or service closes on death. |
| Active | Suspended | Maker and checker approve suspension of this type with reason. |
| Suspended | Active | Maker and checker verify cure and eligibility, parent active and within dates. |
| Active or Suspended | Closed | Maker and checker approve cessation or service applies terminal parent change. Record exclusive end today. |

Approved is a reservation, including future starts. Complete due approvals immediately or during daily processing. If eligibility is lost, keep the approval blocked with an auditable reason until restored or cancelled. Never imply current activation from a date alone. Rejected, Cancelled and Closed are terminal. Closing a single type leaves the parent and siblings alone. A later request needs a fresh non-overlapping interval.

### D. Representative mandate (stretch)

| From | To | Who and guard | Effect |
|---|---|---|---|
| None | Offered | Client's owner. Both parties active full taxpayers, no other offered or accepted mandate for the pair, actions and kind from the pack, licence reference where the kind needs one, representative below the client cap | Record the grant. Nothing is in force yet. |
| Offered | Accepted | Representative's owner before valid until | In force from the later of valid from and acceptance day until valid until. |
| Offered | Declined | Representative's owner | None. |
| Offered | Withdrawn | Client's owner | None. |
| Offered or Accepted | Expired | Service at valid until. Reads treat it as expired before the daily job records it. | No further on-behalf action. |
| Accepted | Revoked | Client's owner with reason, effective immediately | Later on-behalf commands fail. |
| Accepted | Renounced | Representative's owner with reason | Later on-behalf commands fail. |
| Offered or Accepted | Ended | Service when the client or the representative enters a terminal status | Record the cause. |

All states except Offered and Accepted are terminal. To change scope, revoke and grant again. While the client or the representative is Dormant or Suspended, on-behalf writes are refused exactly as the client's own would be, but the mandate itself is unchanged.

## 3. Business rules and design decisions

### Identity, duplicates and review

1. **Issue once.** A TIN is text. Reserve a positive serial safely across concurrent workers, pad on the left, apply the pack checksum, skip forbidden results and already used numbers. Enforce permanent uniqueness at commit. Gaps are acceptable. Refuse exhaustion explicitly, never wrap. Validation checks the entire string, exact length, alphabet, range and checksum. Valid syntax alone proves neither issuance nor ownership. No fixture exceptions. Use a single pack rule, named by the check algorithm setting, for both issue and validation. The identifier format and algorithm are fixed once any TIN exists.
2. **Block exact collisions.** Normalise identifiers under the pack before matching. For a person, compare issuer, document kind and full number. For an organisation, compare incorporation country and company number regardless of trading name. Search across offices, full and light paths, archived parties and reserved applications. Screen on entry, submission and final decision. Partial drafts warn without reserving. A complete exact collision blocks creation or submission without revealing a candidate. Concurrent submissions for the same key have one winner. Exclude the request's own reservation. A verified same-party conversion or amendment also excludes that party's identity and other proposals for the same verified party. Compare the original identity again before applying either change. Close the name-change gap.
3. **Review uncertain matches.** Compare like kinds using the pack name rule. Include past rejections for the same key outside the current lineage as a review signal. Evaluate remaining candidates even if one is dismissed. Keep each outcome per revision and candidate. A scoped checker records distinct with reason or confirms and rejects. A newly discovered candidate at approval returns the case to Held. Never auto-merge. A failed search stops processing. Preserve the review trail and disallow bypass.
4. **Separate duties.** A checker may review and decide but may never be any contributor to that request, even after role or office changes. Trust authenticated principal, office and verified ownership only. No override. For this scope use two people and automatic atomic completion. An existing owner's unrelated application cannot be claimed by typing its TIN.
5. **Minimise disclosure.** Applicants see their own progress, safe actionable reasons and profile, never candidate details, internal flags or other parties. Staff need both operation permission and office scope, including for lists and lookups by TIN. Cross-office candidates may signal a hold without revealing the other record. The demo checker can resolve from evidence about the submitted party. Unauthenticated requests receive 401, forbidden actions 403, unknown or concealed individual resources 404, malformed input 400, invalid fields 422, conflicts 409, unavailable mandatory local services 503 and an exceeded public lookup limit 429. A saved hold returns the actual held state. Errors carry a stable reason, safe message, affected fields if relevant and correlation reference. A failed query never looks like an empty success.

### Tax choices and activity

- An active full taxpayer may request zero or more enabled types in one submission or later. Check all selections together before accepting a batch. One invalid choice rejects the batch with per-choice reasons. No automatic income tax from identity alone. Here a type needs its own approval and completion, including customs/excise.
- Require an enabled edition on the requested date and an eligible kind, residence and profile as in section 4. Unregistered parties can select a start of “on completion”. Resolve that to the registration day. For later requests allow today or a future date within the pack horizon. No backdating before registration or submission. At decision use the later of requested day and approval day. If a blocked activation runs late, use actual completion day as the effective start and retain the original request. An interval includes start and excludes end. Same-day closure leaves an empty interval with history.
- One pending, approved, active or suspended registration per party and type, enforced through concurrent requests and retries. Suspended still reserves the type. Evaluate an as-of query from the dated history, with the last committed transition breaking same-day ties. Never infer past eligibility from present status. Stretch filing uses both present eligibility and period membership.
- Recompute size and service group on full completion, conversion and approved economic change. Preserve the exact profile revision, pack, rule reasons and prior result. Use the two output dimensions in section 4 so a size band and an HNWI or informal service route can coexist. Segmentation does not approve, refuse or create a type.
- Count registration, approved substantive profile change, type activation or reactivation, taxpayer reactivation and accepted VAT filing as activity. Exclude logins, views, failed attempts, service retries and risk deliveries. The daily job calculates elapsed local calendar days since the latest qualifying date, rechecks under the current revision and applies dormancy once at or above the threshold. Missing history is an explicit exception for review. Process missed days on restart. Use explicit statuses here.
- For light entry require identity, proof, residence, contact, physical address, activity, sector and trade direction. Require economic activity even for an occasional individual in this demo. Omit domestic financial fields, bank and type selections. One pass per party over the demo lifetime. A known full taxpayer must use the regular customs type. A non-resident may apply directly for full registration under the pack. On conversion rerun all full checks, keep the identity link and remove pass usability in the same commit. A failed conversion leaves the original expiry unchanged. Trading permission under the TIN still requires active customs/excise. No trade volume counters or consignments.

### External checks, customs exchange and risk

**Authorise each exchange.** For every provider call, risk delivery, customs or single-window reply, including a retry, require an enabled, in-date legal or MoU record for the exact recipient, purpose and fields. Validate current authority even if an earlier pack allowed the operation. Unknown, expired, revoked, ambiguous or insufficient authority means send nothing and log a withheld outcome. A required verification stays held. A blocked outbound delivery remains visible for retry after restoration. Never fall back to wider data or treat self-service consent as the configured instrument. This is a simulated policy control, with no assertion of legal sufficiency.

**Checks.** Civil compares document, official name and birth date for individuals. Company compares issuer, company number, registered name, incorporation date and active standing. After the identity match, Bank checks control by the same subject using the provider receipt whenever a bank reference is supplied. Keep Bank pending until the identity match. Match by normalised keys and names and exact dates. Every applicable check must match the submitted revision before approval. Here disabled or absent required adapters are unavailable. Use deterministic local test doubles selected by the test environment, never by applicant input.

| Outcome | Consequence and recovery |
|---|---|
| Not applicable | Record why the rule excludes the check. Only excluded checks may skip. |
| Pending | Hold until current attempt completes. A timeout becomes unavailable. |
| Match | Store receipt, provider, attempt and time. Clear only this provider's hold. |
| Missing record, mismatch or inactive company | Hold for correction or reasoned rejection. Never infer success from lack of data. |
| Unavailable, timeout or malformed response | Hold. Retry transient failures to the pack limit. Leave exhaustion visible. |
| Sharing withheld | Hold without calling the provider. Retry after a valid basis exists. |

Ignore late or repeated results for superseded revisions or attempts, with audit. On correction restart all checks. After exhausted retries an authorised checker may request a new check cycle with reason and history, without manually asserting a match.

**Risk.** On submission compute an internal preview. On full or light completion, conversion and approved profile changes evaluate again and persist the result and any delivery intent atomically. An importer is new on the first approved declaration of import intent for the party across both paths. Retain the original date even across conversion. Use the window when evaluating the profile. The last recorded decision remains visible until superseded by another evaluation, including after the window elapses. A missing light-path refund input cannot satisfy a positive refund test. Apply the rules in section 4 independently and collect every reason. A flag requests joint review and is never a finding of wrongdoing. The target uses explicit trade and financial inputs and never treats foreign nationality as a risk trigger.

**Delivery.** Send review events to the local joint risk receiver immediately after commit. A receiver outage cannot erase an assessment. Persist retries across restart, deduplicate by event reference at the receiver and record acknowledgement. A standard result creates no high-risk alert. Customs and the national single window can query the latest profile through separate authorised interfaces. A live pass qualifies independently for customs until it expires, is converted or is revoked. Return restricted for an unusable pass. For TIN enquiries return restricted for an inactive parent or missing active customs type. For an otherwise eligible trader with a current flag return review required even if delivery is outstanding. Show this answer before any consignment. No goods clearance or automated sanction. Do not offer an unqualified positive answer if risk evaluation failed.

### Exchange crosswalk

These are proposed semantic mappings for an adapter, with local field names. Verify version, licensing and the receiving system's profile before implementing a WCO Data Model message. No WCO field definitions, identifiers or conformance claims are included.

| Local information | Exchange concept | Standard or boundary |
|---|---|---|
| TIN or live pass, issuing jurisdiction, identifier kind | Trader identity and issuing authority | WCO Data Model party identification, UN/CEFACT trade party identifier, ISO 3166-1 issuer |
| Kind, official display name, trading name | Party classification, name and alias | WCO party context and UN/CEFACT trade party. Send only the authorised name. |
| Import and export intent | Prospective importer and exporter roles | WCO trade party roles. Intent does not establish a declaration. |
| Physical address lines, locality, region, postal code, country | Trader location | WCO party address and UN/CEFACT trade address. Apply ISO country and subdivision crosswalk where available. |
| Legal form, incorporation country | Legal status and jurisdiction | ISO 20275 where mapped, otherwise explicitly local. Never invent an assigned form. |
| Primary sector | Activity | ISIC Rev.4. A local extension unless recipient supports it. |
| Eligibility, pass expiry, review indication | Local registry response | Bilateral extension, separate from WCO identity. Do not export raw check results, documents, wealth or bank data to customs. |
| Successor Trader ID (merger stretch) | Related trader succession | Bilateral extension, customs only under Example 4. Never send controlling persons or mandates. |

### Registry stretch rules

**S1 · Check algorithm (REG-001).**
- The TIN check rule is a named pack setting with three choices:
  - weighted mod 11 with a weight list, one check digit, skipping serials whose remainder is 10
  - Luhn, one check digit, no weights, no skipped serials
  - ISO 7064 Mod 97-10, two check digits, no weights
- The total length is the serial digits plus the algorithm's check digits. The same rule issues and validates. The Republic of Example keeps weighted mod 11.
- The format and algorithm are fixed for the life of an installation. Once any TIN exists, startup refuses a pack that changes either, so existing parties are never renumbered.
- The startup substitution check applies to every algorithm. Document what each algorithm is known to miss: Luhn misses some adjacent transpositions, such as 09 and 90. Mod 11 with the skip rule leaves about one serial in eleven unused.
- CivicLevy has no exceptions.

**S2 · Public validity (REG-019).**
- One unauthenticated read takes a TIN and answers:
  - active or not active
  - VAT registered or not
  - the public display name where the pack allows it
  - the answer time
  - a fresh consultation reference
- "Active" means taxpayer status Active. "VAT registered" means an active VAT membership today; Approved or Suspended does not count.
- Never-issued, Dormant, Suspended and every terminal status get one identical not-active answer with no name. This way the answer never reveals why a TIN is not active.
- Input that fails TIN syntax or checksum returns 422 without any lookup. A pass identifier is not a TIN and fails syntax.
- The answer never contains addresses, identity documents, controlling persons, bank data, office, segment, risk, pass details, mandates or history.
- Each answer needs the in-date Example 7 basis. With no basis the service returns 503 and records a withheld outcome. A per-client and an overall rate limit apply, and an excess returns 429 with a retry time.
- Every lookup, including refusals, is an anonymous audit read with its consultation reference. Scoped auditors can find it.
- The self-service onboarding check must not say more than this public answer.

**S3 · Mandates (REG-016).**
- Dual consent: the client grants and the representative accepts. Staff cannot create, accept or revoke a mandate in this edition.
- A representative acts with their own signed-in identity and names the client explicitly on each command.
- In the same commit as the change, the service checks four things:
  - a mandate between the representative's party and the client is in force today
  - the action is in its scope
  - the tax type is in its scope, where the action concerns a type
  - the client's status permits the action
- A revocation that commits first refuses the command with 403. Earlier actions keep their attribution.
- Dual attribution: history records the representative's principal as actor, plus the client as on-behalf party and the mandate reference.
- The representative becomes a contributor to any application they touch, so the existing rule that a checker cannot be a contributor still holds.
- Never allowed under a mandate: granting or changing mandates, changing the bank reference, status requests and any decision.
- The client sees every mandate and every action taken under it. The representative sees their own mandates and, through them, only the client data their read scope allows. Mandates are never sent to customs, the single window or the public lookup.
- Build one record and one check.

**S4 · Controlling persons (REG-005, basic).**
- An organisation on the full path or on conversion must list one of these:
  - at least one current beneficial owner whose ownership or voting share is at least the pack threshold, or whose basis is other control
  - if no one qualifies, exactly one senior managing official with a fallback reason
- The current direct ownership percentages may total at most 100. A person may appear only once, and a listed TIN must pass syntax.
- Whether a listed TIN belongs to a registered individual is shown to scoped staff as a match indicator, never to the applicant.
- Owners are declared, not verified, in this edition. They change only through the profile amendment workflow, which ends an owner by end date instead of deleting.
- The light path does not collect owners. Controlling persons are never exchanged or shown publicly, and reads of them are audited like other protected profile data.
- Nested corporate owners, trusts and graph queries are out of scope.

**S5 · Liquidation and merger (REG-014).**
- Both are reasoned maker-checker status requests with evidence. They mirror Deceased:
  - pending applications and type requests are cancelled with reason
  - types close with an exclusive end today
  - open obligations stay as history held for review
- At decision the successor is rechecked: it must still be an active full organisation taxpayer, a different party, and not itself terminal. Cycles are impossible because a predecessor becomes terminal.
- A customs enquiry on a merged TIN is restricted and carries the successor's Trader ID. The single window receives restricted only. The public lookup answers not active.
- A duplicate record is never "merged". A confirmed duplicate is still rejected under rule 3. The word Merged means only the business event.

## 4. Country pack | Republic of Example

All values below are illustrative policy for a fictional installation. Settings in this section are **P**, required unless explicitly optional. Names and labels are text, catalogues are unique codes with display labels, switches are flags, times are local, amounts use pack money, thresholds include the lower boundary. Only the synthetic edition accepts local country aliases. Keep non-negotiable controls such as uniqueness, separation of duties, scoped access and history in the core.

### Catalogue and rules

| Configurable settings | Complete demo values |
|---|---|
| Pack identity, edition, validity, clock | Republic of Example, edition EXAMPLE-1, valid from 1 January 2026 through 31 December 2035. UTC, Gregorian calendar. One active edition, immutable once used. |
| Jurisdictions and formats | HOME for the fictional home and AWAY for a fictional external issuer. Local aliases only, no asserted ISO assignment. ISO 3166-1 alpha-2 mapping required for real exchanges. Local subdivisions North and South, no assigned ISO 3166-2 codes. |
| Language, labels, names, units | English only, default English. Use the English labels in these tables. Given names then family name, both required. Example units, two decimal places, round half up once where specified. No currency conversion. |
| Supported parties and evidence | Individuals and organisations, resident and non-resident. Resident individual uses HOME identity card or a passport from either issuer. Non-resident individual uses AWAY passport. Organisations require incorporation proof from their issuer. One synthetic evidence token per primary proof, 8 to 32 letters or digits. |
| Identifier formats and canonicalisation | Uppercase Latin letters, remove spaces and hyphens, preserve zeros, reject other separators. Card has 9 digits, passport has 2 letters then 6 digits, company number has 8 digits. Passport expiry required, others have no expiry. Bank token has 12 letters or digits. |
| Addresses and contact | HOME requires region and a 5-digit postcode. AWAY permits optional region and postcode up to 12 letters or digits. Postal follows same rule when supplied. Phone starts with a plus and 8 to 15 digits. Require email or phone. |
| Legal forms and sectors | Company and cooperative for either issuer, local forms with empty ISO 20275 mappings. ISIC Rev.4 subset 4690 for general wholesale and 6201 for programming. Non-trading individuals may omit sector. |
| Routing, roles and permission sets | Fictional offices A and B. Use the first physical address. HOME South routes to B, others to A. Until supplied, self-service drafts are owner-only and assisted drafts use the maker's office. Recheck routing on first submission. Later amendments do not transfer offices. Applicant handles own applications, types, reads and VAT. Maker captures, edits, submits, reads and proposes status changes. Checker reads, resolves holds, retries and decides. Auditor reads history. Service performs the automatic steps only. Staff access limited to active assigned office. Each exchange recipient has a distinct verified identity restricted to its grants. For audit use the party's office on self-service or automated work, or an explicit unassigned marker before routing. Mark unauthenticated attempts as anonymous. |
| Permanent identifier | Numeric, no prefix, eight serial digits plus one check digit. Check algorithm weighted mod 11 (the S1 stretch adds Luhn and ISO 7064 Mod 97-10 as test-only variants). Serials 1 through 99,999,999. Left to right weights 9, 8, 7, 6, 5, 4, 3, 2. Sum the eight weighted digits and take the remainder on division by 11. Append that remainder except skip 10. |
| Name comparison | Unicode compatibility normalisation and case folding, replace punctuation and whitespace runs with one space, trim ends. Compare official names, also aliases when supplied. Flag equality or a single character insertion, deletion or substitution if both strings are at least five characters long. Shorter names require equality. Record equal birth date or locality as corroboration only. |
| Trading pass | Non-resident or declared occasional trader of either kind with intent and no TIN. One per party. Prefix TEMP followed by eight zero-padded positive serial digits, no check digit, no reuse. Valid 30 calendar days including issue day. Never valid for domestic use. |
| Scheduling and activity policy | Run daily at 01:00, catch up on startup. Expire passes, activate due types, then check dormancy. Threshold 365 elapsed days, qualifying events as listed in section 3. No automatic reactivation. |

**Checksum examples.** Serial one issues 000000012. Serial five gives remainder ten and must be skipped. Serial six issues 000000061. Serial 12345678 gives weighted sum 156 and issues 123456782. Changing any one digit must fail validation. These are invented test vectors. Do not assume a checksum detects every multi-digit error. Serial 99,999,999 issues 999999990. The registry stretch settings below list vectors for the test-only algorithms.

### Tax catalogue and segmentation

All four types follow the pack validity window. Both kinds qualify subject to the following tests. Start horizon is 90 days inclusive from submission, with “on completion” available on initial selection. No automatic enrolment. Only VAT has a filing schedule in scope.

| Enabled type | Residence and additional requirements |
|---|---|
| Income tax | Resident, including an individual without a business. |
| VAT | Resident with economic activity. Annual turnover at least 500,000 qualifies directly. From 100,000 up to but excluding 500,000 require voluntary election. Below 100,000 refuse. |
| PAYE | Resident employer with at least one employee. |
| Customs/excise | Either residence with economic activity and import or export intent. One combined registration. |

**Size order.** A non-trading individual with zero turnover, no employees and no trade intent receives Individual. Require economic activity for positive turnover, employees or trade intent. For economic activity, turnover below 100,000 is Micro, from 100,000 is Small, from 1,000,000 is Medium and from 10,000,000 is Large. Apply a Small minimum to importers or exporters and a Medium minimum to sector 4690 traders with either intent. Never lower a larger result. Store all applied reasons.

**Service group order.** An individual declaring at least 5,000,000 in net assets routes to HNWI first. Next route Large to Large. Next route economically active individuals declaring informal activity with Micro size to Informal. Route remaining Micro, Small and Medium to SME and remaining Individual to Individual. Temporary parties get a customs-only route pending conversion, without fabricated domestic size.

### Checks, sharing and VAT

| Configurable settings | Demo values |
|---|---|
| Required checks and retry policy | Civil for each individual, Company for each organisation, Bank for each supplied token. Full and light use the same identity gates. Local simulations only. Two-second timeout. Three attempts per cycle, retry after one then five minutes. No automatic retries on business mismatch. |
| Risk rules and horizon | New importer window is 90 days starting on first approved import intent. Flag new importer with expected refund at least 50,000. Separately flag a newly incorporated importer aged under 30 days with zero employees and zero turnover as a possible shell for review. Missing inputs never mean zero. Any trigger gives Review, otherwise Standard. |
| Joint delivery | Local receiver, immediate first attempt. Retry after one and five minutes then every 30 minutes while pending. Resolve withheld delivery on restored authority. Use current risk for enquiries. |
| VAT stretch | One simple monthly edition, Simple VAT 1. First period begins on effective activation day and ends on that month's last day. Subsequent periods are whole calendar months. Due on the 20th of the following month, no holiday adjustment. Illustrative rate 10 percent. Nil allowed. |

Every entry below is an enabled **fictional MoU**, except stretch Example 7, which is a fictional published-law notice, with the same inclusive start and exclusive end of 1 January 2026 and 1 January 2036. Each reference authorises only its row. Each exchange also carries a non-identifying correlation reference. Local test doubles are the only permitted destinations. There is no default grant.

| Instrument | Recipient and purpose | Permitted outbound business fields |
|---|---|---|
| Example 1 | Civil, verify individual | Issuer, document kind and number, official name, birth date |
| Example 2 | Company, verify organisation | Incorporation country, company number, registered name and incorporation date |
| Example 3 | Bank, validate ownership | Bank token and verified subject evidence token |
| Example 4 | Customs, trader enquiry | Trader ID, identifier kind, issuer, official display name, import and export roles, eligibility, pass end if applicable, review indication, successor Trader ID for a merged party (stretch) |
| Example 5 | Single window, trader enquiry | Trader ID, identifier kind, issuer, eligibility, pass end if applicable, review indication |
| Example 6 | Joint risk receiver, registration review | Event reference, Trader ID, review reasons, assessment time and revision |
| Example 7 (stretch) | Public, TIN validity | TIN, active indication, VAT registration indication, public display name where allowed, answer time, consultation reference |

**Startup gate.** Reject a missing, unrecognised or inactive edition, duplicate or unknown settings, invalid dates, overlapping grants, unsupported rules, missing references, inconsistent formats, overlapping identifier spaces, an unknown check algorithm, weights supplied for an algorithm that takes none, an identifier format or algorithm that differs from already issued TINs, wrong weight count, nonpositive weights, an ownership threshold outside 0 to 100, mandate kinds naming unknown actions, a nonpositive client cap or rate limit, impossible ranges, unordered thresholds, invalid activity codes, absent language defaults, invalid calendars or a recipient asking for unrecognised fields. Check that the configured checksum detects single substitutions and admits serials. An explicitly disabled or expired grant is valid configuration with sharing withheld. Pin policy on submission. Keep earlier editions readable. An in-flight application whose edition is no longer effective must be returned for resubmission before approval. Never silently renumber existing parties. The demo loads one edition and needs no live editor.

**Stretch calculation.** Create the first obligation exactly once on VAT activation, then the next when a new month starts while eligible. Backfill missed eligible periods from dated history on restart. No new periods during a suspension. Where eligibility is interrupted or ends during an open period, mark the obligation held for review and retain its original dates. Held periods also block voluntary deregistration. Only uninterrupted periods can be filed in this stretch. Handling partial cessations and resolving held periods are outside scope. Never create a second original in the same month. Submit only after period end against an open obligation with active taxpayer and VAT. Require both amounts and declaration. For a nil return both amounts must be zero. Otherwise require at least one positive amount. Multiply taxable sales by the rate and round half up to two places, then subtract deductible input. Negative is a stored credit value only. Late filing remains possible. Save content, signed net, submission instant, fulfilment and history together. No assessment, payment, penalty or ledger action.

### Registry stretch settings

| Configurable settings | Demo values |
|---|---|
| Check algorithm | Weighted mod 11 for edition EXAMPLE-1, as in section 4. Two test-only variants run only on blank test databases: EXAMPLE-1-LUHN (eight serial digits plus one Luhn digit, nine characters) and EXAMPLE-1-M97 (eight serial digits plus two ISO 7064 Mod 97-10 digits, ten characters). |
| Check vectors | Serials 1, 5, 6, 12,345,678 and 99,999,999. Mod 11 gives 000000012, skip, 000000061, 123456782 and 999999990. Luhn gives 000000018, 000000059, 000000067, 123456782 and 999999998. Mod 97-10 gives 0000000195, 0000000583, 0000000680, 1234567889 and 9999999952. 12,345,678 happens to produce the same nine characters under mod 11 and Luhn, so tests must not use it alone to prove which algorithm is active. |
| Public validity lookup | Enabled. 30 queries per rolling minute per client address and 600 overall, with retry time in whole seconds. The name is shown for organisations and economically active individuals only. Basis Example 7. |
| Representative kinds | Tax practitioner, licence PR plus six digits. Customs broker, licence CB plus six digits, allowed only read actions and customs/excise type requests. Corporate officer, no licence, organisation clients only, and the representative must be an individual. No live licence check. At most 50 accepted mandates per representative. Valid until is required and at most 365 days after start. |
| Mandate actions | Read profile and history, propose a profile amendment, request a tax type, and withdraw a pending request the representative made. Once the VAT stretch exists, also file a VAT return. Never offered: granting mandates, bank changes, status requests and decisions. |
| Controlling persons | Threshold 25 percent inclusive on ownership or voting. Bases are ownership, voting rights and other control. The senior managing official fallback is allowed only when no beneficial owner qualifies, with a reason. Required on the full path and on conversion for organisations. |
| Lifecycle stretch | Liquidated and Merged for organisations only. The successor must be an active full organisation taxpayer. Evidence reference 8 to 32 letters or digits, as for other events. |
| Sharing basis Example 7 | Fictional published-law notice, valid 1 January 2026 to 1 January 2036. Recipient: public. Purpose: TIN validity. Fields: TIN, active indication, VAT registration indication, public display name where allowed, answer time and consultation reference. |

## 5. Build backlog

Read in order. Dependencies are minimum prerequisites, including their own dependencies. Estimates are planning minutes for one focused coding cycle including the stated tests, assuming a prepared environment. Each item changes only its named slice. R1 to R6 establish the working base. Later items extend the earlier checks and examples. A scenario introduced early must pass with all subsequent controls enabled at final acceptance. No incomplete build is ready for live data.

Each cycle must exercise its Given/When/Then cases, retain earlier tests, update the operation description and leave the event quality gate unchanged and green. Exercise public behaviour with synthetic data. For persistent changes check the saved result through an independent read. Use a controllable business clock. R14 joins these cases into one repeatable suite. Sections 1 to 4 supply shared rules without requiring private material.

**Planning risk.** The 38 registry cycles add up to 23 hours of sequential work before retries, review and setup. The first six capabilities alone account for 9 hours 45 minutes, which may exceed the first two evening sessions. Use the trial night for unfinished R5 and R6 work as planned. Keep VAT last and reserve its additional 1 hour 50 minutes only after the registry journeys pass. The registry stretch S1a to S6a adds 5 hours 15 minutes under the same rule. S1a alone may be swapped into the R4 night.

### R1 · Foundation

**R1a · Start the service** | 25 min | Depends on none

Create a fresh Go module and a single binary using standard library HTTP. Expose liveness, readiness and predictable safe errors. Make the clock replaceable for tests. Outside scope are business endpoints and a web application.

- Given a clean build, when the binary starts, then liveness succeeds and an unknown route returns a safe 404.
- Given a startup dependency is absent, when readiness is queried, then it never reports ready.

**R1b · Establish durable storage** | 35 min | Depends on R1a

Connect PostgreSQL through pgx, use goose for ordered migrations and prove a transactional write with a disposable database. Tie readiness to connectivity and expected schema. Outside scope are registry tables and external services.

- Given a blank database, when initialisation runs twice, then the second run leaves the same usable schema.
- Given a failed transaction or interrupted migration, when restarted, then partial changes are absent and an incompatible schema cannot serve traffic.

**R1c · Measure the build** | 35 min | Depends on R1b

Set up CI for clean Go build, unit tests, coverage, database smoke tests and SonarQube analysis. Record actual test counts, elapsed time and gate result. Outside scope are deployment and agent orchestration.

- Given provisioned dependencies on the event server, when timed from a clean build through unit tests, then elapsed time is under one minute and test counts are positive.
- Given missing coverage, failed tests or a failed gate, when CI reports, then it cannot claim success. A passing run shows coverage and a green unchanged gate.

### R2 · Country pack

**R2a · Load the fictional catalogue** | 35 min | Depends on R1c

Read the section 4 edition, clock, labels, offices, contact, identity, sector and legal-form catalogues. Expose safe public choices for self-service. Outside scope are policy editing and private rule disclosure.

- Given the demo pack, when started, then the active edition and enabled choices are readable.
- Given a repeated sector, unsupported country mapping or absent default language, when started, then startup fails naming the setting without exposing values.

**R2b · Validate policy before use** | 45 min | Depends on R2a

Load remaining policy groups and check ranges, cross-references, calendars, basis scopes and rule versions. Carry the edition into decisions. Outside scope are hot reload and calculating actual registrations.

- Given misordered size thresholds, invalid weight count or overlapping grants, when loaded separately, then each prevents startup.
- Given one deliberately disabled grant, when the rest is valid, then startup succeeds and that exchange is disabled.

### R3 · Parties and self-service

**R3a · Identify actors and record changes** | 45 min | Depends on R2b

Provide trusted synthetic principals for journeys, enforce ownership and office duties, and supply shared change history, revision checking and retry receipts for subsequent writes. Outside scope are live identity providers and a staff directory.

- Given no identity or an unassigned active office, when protected access is attempted, then the service refuses it.
- Given an authorised synthetic write, when replayed and then changed under the same key, then replay returns one result and changed content conflicts. A failed history write rolls back the change.

**R3b · Capture a person** | 40 min | Depends on R3a

Create, read and revise individual drafts with scoped ownership, identity, evidence, address and contact validation. Show which required details are missing. Outside scope are approvals, uploads and live verification.

- Given a sparse draft, when a valid card, name, birth date, evidence, address and phone are saved, then a fresh read shows the new revision and history for both writes.
- Given a future birth date, malformed card or missing contact at completeness check, when validated, then the relevant fields are identified and no identity is issued.

**R3c · Capture an organisation and economic facts** | 40 min | Depends on R3b

Reuse contact and address rules for organisations. Accept legal form, issuer, number, incorporation date, activity, turnover, employees, trade intent, refund expectation and conditional financial evidence for applicable parties. Outside scope are segments and provider calls.

- Given a valid company with a trading alias, when saved and reopened, then official and trading names remain distinct and leading zeros survive.
- Given an unsupported form, mixed subtype, negative amount or positive refund without a bank token, when checked for submission, then the invalid fields prevent progress.

### R4 · Permanent TIN

**R4a · Validate the configured TIN** | 25 min | Depends on R2b

Implement the configured serial and checksum rule with tests across its range. Prove the configured substitution property at startup. Outside scope are allocation and checking real ownership.

- Given the four worked serials, when evaluated, then the three usable values validate and five is skipped.
- Given many valid samples including range edges, when any single digit changes or width is wrong, then validation fails.

**R4b · Allocate without collisions** | 30 min | Depends on R4a, R3a

Reserve a permanent number within a completion transaction, skipping forbidden or used values. Preserve prior assignments and enforce one per subject. Outside scope is a public number generator.

- Given parallel distinct completions, when allocating, then all committed TINs are unique and validate.
- Given a retry or exhausted range, when allocation runs, then the same subject keeps the prior value and exhaustion creates no partial registration.

### R5 · Duplicate prevention

**R5a · Reserve exact keys** | 40 min | Depends on R3c

Compare full identity keys at entry and supply the atomic submission reservation and final recheck. Include pending and historical records across scopes. Outside scope are name matching and merging.

- Given an existing card or company number, when a different name and spacing are used with the same issuer, then entry is blocked without disclosing a party.
- Given competing submissions, when the same key is reserved concurrently, then one wins. The same number under a distinct authorised issuer remains distinct.

**R5b · Explain possible matches** | 35 min | Depends on R5a

Apply the name rule and prior rejection screening. Persist review candidates, reasons and independent resolutions by revision. Outside scope are statistical matching and automatic consolidation.

- Given different numbers and names differing by one letter in a long name, when screened, then a review candidate appears. A two-edit difference alone does not qualify.
- Given two candidates, when one is dismissed with a reason, then the other still blocks approval and correction invalidates earlier clearances.

### R6 · Registration decisions

**R6a · Submit and hold** | 40 min | Depends on R5b

Expose submit, review queue, duplicate resolution and withdrawal. Pin the edition, validate completeness, reserve exact keys and move possible matches to Held. Supply the check gate that R11 will populate. Outside scope are approval and external checks.

- Given complete unique and uncertain drafts, when submitted, then one is Submitted and the other Held. Only a scoped reviewer can resolve it.
- Given a held submission, when withdrawn, then its reservation is released and its history survives. Missing evidence never enters the queue.

**R6b · Return, reject and resubmit** | 35 min | Depends on R6a

Enforce independent decisions across all contributors. Require reasons, retain prior versions and allow correction and resubmission within the original lineage. Outside scope are appeal and exceptional override.

- Given a contributor with a checker role or another office's checker, when either tries to decide, then access is denied.
- Given a reasoned rejection, when the owner corrects and resubmits, then the previous rejection remains readable, checks rerun and no TIN yet exists. A blank rejection reason fails.

**R6c · Complete full registration** | 45 min | Depends on R6b, R4b

Recheck the submitted revision and complete an independent approval atomically with party, TIN, active taxpayer, owner binding and both history events. Provide scoped lookup by TIN and own profile. Outside scope are automatic tax activation and printing.

- Given a clear submission, when a different authorised checker approves twice with the same key, then one active taxpayer, one TIN and one sequence of decisions exist.
- Given a hold, stale review or interrupted commit, when approval is attempted, then no additional taxpayer or usable TIN exists.

**R6d · Amend the same profile** | 35 min | Depends on R6c

Use the application workflow for allowed profile changes, basing each proposal on the current approved revision. Outside scope are identity replacement and ownership transfer.

- Given an approved address, when a new address is proposed, then the old address stays effective until independent completion and the TIN remains unchanged.
- Given competing amendments, when one completes first, then the other conflicts. An attempted identity change is refused.

### R7 · Tax-type registration

**R7a · Offer eligible choices** | 35 min | Depends on R6d

Apply section 4 to selections at onboarding and later requests. Show eligibility and safe reasons. Recheck affected registrations on amendment. Outside scope are storing decisions and generating obligations.

- Given turnover of 99,999.99, 100,000 and 500,000 for eligible businesses, when VAT is evaluated, then results are refused, voluntary only and directly eligible.
- Given no employees or no trade intent, when PAYE or customs respectively is requested, then it fails. A resident without business can select income tax.

**R7b · Record pending types** | 35 min | Depends on R7a

Persist a validated batch at full completion or by later authorised request. Preserve contributor history, requested dates and exclusivity. Outside scope are activation and certificates.

- Given four valid selections, when full registration completes, then four pending requests share one taxpayer. An invalid choice blocks the entire batch.
- Given two concurrent requests for the same type, when saved, then at most one pending reservation remains. Yesterday and day 91 are refused on later requests.

**R7c · Approve and activate when due** | 45 min | Depends on R7b

Record independent approval, rejection and withdrawal. Complete due approvals once, store effective dates and schedule facts, expose dated membership and a repeatable due-work operation. Outside scope are the scheduler and filing.

- Given today and future starts, when independently approved, then only today's type activates. Running due work twice on the future day activates the other once.
- Given a pending type, when activation is attempted without approval, then it fails. Rejection leaves no membership and permits a fresh request.

**R7d · Manage a single type** | 35 min | Depends on R7c

Provide reasoned status proposals, independent decisions, cancellation of unused approvals, suspension, reactivation and closure. Outside scope is changing the taxpayer's own status.

- Given two active types, when one is suspended, then the sibling remains eligible and the suspended type still prevents duplication.
- Given a cured suspension, when reactivated then closed on a later day, then historical membership respects the exclusive end and a later non-overlapping request is possible.

### R8 · Segmentation

**R8a · Calculate size and service group** | 30 min | Depends on R7a

Apply the ordered thresholds, trade floors and group precedence as explainable decisions. Outside scope are persistence and risk scoring.

- Given turnover at each size boundary and one minor unit below, when classified without trade intent, then each crosses only at the boundary.
- Given a low-turnover 4690 exporter, when classified, then size is Medium. A qualifying high-asset individual receives HNWI regardless of size.

**R8b · Keep the decision history** | 25 min | Depends on R8a, R7d

Save segmentation with full completion and approved economic amendments. Expose the current result and protected explanation to scoped staff. Outside scope is a separate segmentation service.

- Given a Micro informal trader, when an approved turnover change reaches Large, then the route changes from Informal to Large and both input revisions remain explainable.
- Given an unapproved edit, when read by staff, then the current group remains unchanged.

### R9 · Lifecycle

**R9a · Restrict and reactivate** | 40 min | Depends on R8b

Extend reasoned status requests to parent suspension and verified reactivation. Derive effective permissions from both parent and type history. Outside scope are terminal changes.

- Given an active trader, when independently suspended, then new type requests and activations stop while prior dated membership remains readable.
- Given the same maker or absent proof, when reactivation is attempted, then it fails. A verified independent decision restores only eligible types.

**R9b · Schedule dormancy and due work** | 45 min | Depends on R9a

Track qualifying activity, schedule the daily run, catch up after downtime and guard against parallel runs. Apply the dormancy boundary and due activation in pack order. Outside scope are reminders.

- Given inactivity of 364 and 365 days, when the daily run repeats, then only the latter becomes Dormant with one event. A read never resets age.
- Given a qualifying update before the job commits or a pending status request, when the job rechecks, then it skips the stale candidate. Restart catches up a missed activation.

**R9c · Archive terminal cases** | 35 min | Depends on R9b

Close types and archive a deregistered or confirmed deceased taxpayer under section 2. Preserve proof, timeline and identifiers. Outside scope are estate administration and external case systems.

- Given an outstanding local request, when deregistration is proposed for approval, then it cannot complete until resolved. Successful closure permanently reserves the TIN.
- Given confirmed death of an individual, when approved, then pending work is cancelled and active types close. An organisation cannot enter Deceased and neither terminal state can reactivate.

### R10 · Light traders

**R10a · Issue a limited pass** | 40 min | Depends on R9c

Offer the light application, reuse identity checks and independent review, and issue a time-bound customs identifier from its own range. Outside scope are any domestic obligations.

- Given a qualifying non-resident or occasional trader, when approved, then only a party and live pass exist, with no permanent TIN, type or obligation.
- Given a known full party, absent trade intent or a domestic selection, when light entry is attempted, then it is refused.

**R10b · Enforce expiry and revocation** | 25 min | Depends on R10a

Check pass validity at read time and during daily processing. Record independent revocation and keep previous use traceable. Outside scope are extensions and trade clearance.

- Given issue on 1 March, when checked on 30 and 31 March, then the first is live and the second expired even before the job.
- Given a revoked pass, when replayed or re-requested, then no live pass is restored and history remains.

**R10c · Convert without duplication** | 35 min | Depends on R10b

Accept full evidence from the verified pass owner. Link the permanent TIN, segment and selected types to the same party and retire the pass atomically. Outside scope is merging unrelated records.

- Given a live or expired pass, when conversion completes, then one party and one TIN remain, with no pass access. The customs type still needs approval.
- Given missing evidence, wrong ownership or a failed commit, when conversion is tried, then the existing pass and its original end are unchanged.

### R11 · Third-party validation

**R11a · Enforce the sharing basis** | 30 min | Depends on R10c

Provide one purpose and field check for all outbound exchanges. Record instrument and outcome, applying current grants at dispatch. Outside scope are live agreements and network calls.

- Given the correct recipient, purpose, fields and dates, when checked, then the precise grant is recorded.
- Given one extra field, an expired instrument or the wrong purpose, when sending is attempted, then the receiver records zero calls and the denial is auditable.

**R11b · Verify identity and account** | 45 min | Depends on R11a

Connect deterministic civil, company and bank simulations to submission for all paths. Record individual outcomes and hold until every required check succeeds. Outside scope are retries and manual overrides.

- Given a matched person, inactive company and mismatched bank holder in separate submissions, when checked, then only the fully matched case can proceed.
- Given a light applicant without a bank token, when the relevant identity matches, then the bank check is explicitly inapplicable. Missing required evidence or a blocked check never passes.

**R11c · Recover safely from outages** | 35 min | Depends on R11b

Handle pending results, timeouts, malformed replies, bounded retries, stale results and authorised new attempts. Keep independent holds intact. Outside scope are real provider protocols.

- Given an unavailable provider, when the clock reaches both retry deadlines, then the third failure leaves a visible hold. A reasoned new cycle can recover.
- Given a corrected application with a duplicate hold, when an old success arrives and the new check later matches, then only the current check clears and the duplicate hold remains.

### R12 · Joint risk and customs exchange

**R12a · Evaluate before first trade** | 35 min | Depends on R11c

Evaluate preview and final risk with the pack rules. Record first import intent across conversions and save one final outcome per revision. Outside scope are training models and deciding guilt.

- Given a new importer declaring 50,000 expected refund, when approved, then a review flag exists immediately. At 49,999.99 the refund rule alone does not fire.
- Given a newly incorporated importer with zero staff and turnover, when approved, then the shell review reason appears. Missing financial inputs on the light path do not fire it.

**R12b · Deliver one logical alert** | 40 min | Depends on R12a

Persist review deliveries with registration and immediately attempt the authorised joint risk simulation. Record retry times, receipts and withholding. Outside scope are external messaging infrastructure and sanctions.

- Given two triggers, when committed, then one event carries both reasons. A rolled-back registration creates none.
- Given a lost acknowledgement and restart, when delivery retries, then the receiver has one logical event. Revoked authority blocks the retry until restored.

**R12c · Answer trader enquiries** | 35 min | Depends on R12b

Expose recipient-scoped simulated customs and single-window lookups using the semantic crosswalk, current status, dates, risk and different field grants. Outside scope are declarations and WCO message generation.

- Given a full active customs member, when both recipients enquire, then both use the TIN as Trader ID and only customs receives the permitted name and roles.
- Given an expired pass or a TIN with a suspended parent or missing customs membership, when checked, then eligibility is restricted. A flagged eligible trader requires review even before alert acknowledgement.

### R13 · Audit and access

**R13a · Record protected reads and refusals** | 35 min | Depends on R12c

Extend write history to successful and denied detail, search, history and recipient reads and failed actions. Record trusted actor, office or channel, purpose and correlation without raw sensitive input. Outside scope is external analytics.

- Given a permitted read and a forbidden lookup, when both finish, then separate audit events identify outcome and actor without disclosing the other taxpayer's data.
- Given unavailable audit storage, when a protected read is requested, then no protected data leaves the service. A denied write creates no business change.

**R13b · Reconstruct a timeline** | 30 min | Depends on R13a

Provide a scoped auditor view filtered by target, time or actor with stable pagination and deterministic ordering. Keep access evidence separate from applicant-safe progress. Outside scope are export and deletion.

- Given edits, automated transitions and retries, when paging the timeline, then every change appears once with actor, office, time and version. Reading the timeline records access without recursive reads.
- Given an applicant or out-of-scope auditor, when requesting internal details, then access fails. No interface can edit the trail.

### R14 · Public contract and proof

**R14a · Publish the API description** | 40 min | Depends on R13b

Consolidate the operation descriptions into an OpenAPI document and readable page. Include permissions, ownership, inputs, dates, retry and revision rules, response states, errors and synthetic examples. Outside scope are staff or taxpayer screens.

- Given the running service, when documented operations are compared to exposed business operations, then every operation and its access policy is covered and the document validates.
- Given the page alone, when following the registration example, then the reader can reproduce submission, hold resolution and approval without private files or embedded credentials.

**R14b · Run the registry journeys** | 45 min | Depends on R14a

Join the incremental scenarios into the section 6 suite using a blank database and real HTTP operations. Include restart, denials and application-level failure recovery. Outside scope are live integrations and the stretch.

- Given two independent clean runs, when the suite finishes, then each R1 through R14 has executed evidence and matching outcomes. A skipped required case fails the suite.
- Given a deliberately failing journey in a test run, when results are collected, then the failed capability is named and success is withheld.

### Registry stretch · only after R14b passes

Suggested order by value per minute: S1a, S5a, S5b, S2a, S4a, S4b, S3a, S3b, then S6a last. S1a may be swapped into the R4 night.

**S1a · Choose the check algorithm** | 30 min | Depends on R4a

Make the TIN check rule a named pack setting with three choices: weighted mod 11 with a weight list, Luhn, and ISO 7064 Mod 97-10. Derive the total length from the serial digits plus the algorithm's check digits, and use the same rule for issue and validation. Refuse at startup a format or algorithm that differs from the one used for issued TINs. Keep weighted mod 11 as the Republic of Example setting. Outside scope are Verhoeff, alphanumeric identifiers and renumbering.

- Given each algorithm on a blank test database, when serials 1, 5, 6, 12,345,678 and 99,999,999 are issued, then the results match the published vectors and only mod 11 skips serial 5. Changing any single digit fails validation under all three.
- Given a database holding issued TINs, when the service starts with a different algorithm or width, then startup fails naming the setting. Given Luhn with a weight list, then startup also fails.

**S2a · Answer public validity checks** | 40 min | Depends on R14b

Expose one unauthenticated read that takes a TIN and returns active or not active, VAT registered or not, the public display name where the pack allows it, the answer time and a fresh consultation reference. Apply the Example 7 basis, the per-client and overall rate limits and anonymous audit. Give never-issued TINs and every non-active status one identical answer. Outside scope are a web page, signed receipts, historical queries, requester identification and bulk lists.

- Given an active VAT company, a dormant taxpayer and a valid but never-issued TIN, when each is queried without sign-in, then the first is active and VAT registered with its registered name. The other two receive identical not-active answers without names. No answer contains address, identity, owner, bank, office, segment or risk data.
- Given the 31st query in one minute from one client, or a disabled basis, when queried, then the service returns 429 or 503 with no taxpayer data. Every lookup, refused or answered, is findable by consultation reference in the audit trail.

**S3a · Grant and end a mandate** | 40 min | Depends on R14b

Let the owner of an active full taxpayer offer a mandate to another active full taxpayer, naming kind, actions, tax types and dates. Record the representative's acceptance or decline, the client's withdrawal or revocation, the representative's renunciation, and expiry at read time and in the daily job. End mandates when either party enters a terminal status. Outside scope are staff-created mandates, scope edits and live licence registers.

- Given an offered mandate, when the representative accepts, then it is in force from its start. When the client revokes it, it is revoked immediately and both parties see the full history.
- Given a second mandate for the same pair, a practitioner without a licence reference, a corporate officer for an individual client, or a representative at the client cap, when offered, then each is refused with field reasons.

**S3b · Act within the mandate** | 45 min | Depends on S3a

Let a representative name the client on reads, profile amendment proposals, type requests and withdrawals of their own pending requests. Check the mandate, action, type and client status in the same commit as the change. Record the representative as actor and contributor, with the client as on-behalf party and the mandate reference. Outside scope are bank changes, status requests, decisions, and filing on behalf unless the VAT stretch exists.

- Given an in-force VAT-only mandate, when the representative requests PAYE or a bank change, then both fail. An address amendment proposal succeeds and only an independent checker can complete it.
- Given a revocation one second before a submission, or racing it, when the submission commits, then it is refused with 403 if the revocation committed first. Earlier submissions keep the representative's attribution.

**S4a · Declare controlling persons** | 40 min | Depends on R14b

Add the controlling-person list to organisation drafts on the full path and on conversion. Require either a beneficial owner at or above the pack threshold or one senior managing official with a reason. Validate identity keys, percentages and dates. Keep the list out of every exchange and the public answer. Outside scope are nested corporate owners, trusts, owner verification and graph queries.

- Given owners of 25 and 20 percent, when submitted, then the application proceeds. Given 24.99 and 20 percent with no senior managing official, then completeness fails until one is added with a reason.
- Given a total above 100 percent, a repeated person or a future start, when checked for submission, then the invalid entries are named and nothing is submitted.

**S4b · Change ownership over time** | 30 min | Depends on S4a, R6d

Allow controlling-person changes through the profile amendment workflow. End an owner by end date instead of deleting, and keep each approved version readable to scoped staff. Outside scope is transferring owners between parties.

- Given an approved company, when an amendment ends one owner and adds another, then the old list stays effective until independent completion and both versions remain readable.
- Given customs and single-window enquiries, or another applicant's read, when the company is queried, then no controlling-person data is returned and the denied read is audited.

**S5a · Record liquidation** | 30 min | Depends on R14b

Add Liquidated to the taxpayer lifecycle for organisations, through a reasoned maker-checker status request with evidence and event date. Close types, cancel pending work, preserve obligations for review and reserve the TIN. Outside scope are liquidator appointment and estate or liquidation obligations.

- Given an active organisation with a pending type request, when liquidation is independently approved, then the request is cancelled, all types close and no reactivation is possible.
- Given an individual, an event date before incorporation, or the maker acting as checker, when liquidation is attempted, then it fails.

**S5b · Record a merger with its successor** | 40 min | Depends on S5a

Add Merged for organisations, requiring a successor that is a different active full organisation taxpayer, rechecked at decision. Apply the liquidation effects and record a permanent successor link on both histories. Customs enquiries return the successor's Trader ID. Outside scope are transferring types, obligations, balances, owners or mandates to the successor.

- Given company A merging into active company B, when independently approved, then A is Merged with a link to B, B's status and types are unchanged, and a customs enquiry on A is restricted and carries B's Trader ID.
- Given A as its own successor, a terminal successor or an individual successor, when proposed or decided, then the request is refused.

**S6a · Publish the TADAT self-score** | 20 min | Depends on R14b

Add the README table from section 7 (table drafted in the stretch fold-in study, data/cl-prd-fold/report.md section 5), with each row linked to the journeys that passed in the latest suite run. Mark rows that are not built and every label not yet checked against the TADAT Field Guide. Outside scope are scores, certification claims and assessment language.

- Given the latest suite results, when the README is checked, then every row that claims a capability cites only passing journeys.
- Given a row whose journey failed or was skipped, when checked, then that row reads not built and no row states a score.

### VAT stretch · only after R14b passes

**V1 · Create the monthly obligation** | 40 min | Depends on R14b

Use VAT activation and monthly processing to create unique open periods and due dates. Include replay, interrupted periods and the deregistration guard. Outside scope are other forms and extensions.

- Given VAT activation on 12 April, when activation and processing repeat, then one April obligation runs from 12 to 30 April, due 20 May. The next eligible month has its own obligation.
- Given pending VAT or a light pass, when processing runs, then no obligation is created. An existing open obligation blocks deregistration.

**V2 · Validate the simple return** | 30 min | Depends on V1

Validate the two entered amounts, nil choice and declaration, deriving output and signed net with the effective fictional edition. Outside scope are assessment, penalties and credits for payment.

- Given sales of 100.05 and deductible input of 12.00, when checked, then output is 10.01 and net is negative 1.99.
- Given explicit zero inputs and nil confirmation, when checked, then net is zero. Missing amounts, contradictory nil, excess precision or missing policy fail.

**V3 · File once and prove persistence** | 40 min | Depends on V2

Accept one original from the verified owner, save immutable values and fulfil the obligation together. Extend audit, OpenAPI and the journey suite. Outside scope are revisions, refunds, payment, assessment and ledger.

- Given an ended open period and active eligibility, when two submissions race, then only one original is saved. On restart its receipt and fulfilled obligation agree.
- Given an unrelated owner, current period or failed persistence, when filing is attempted, then no return is saved and no obligation is consumed.

## 6. Journey tests

Run through the documented API with generated identities, unique synthetic keys, two offices, separate maker and checker principals, an auditor and two unrelated applicants. Use a disposable database, controlled dates within the demo edition and local receivers with inspectable call histories. All journeys start independently. Unless testing failure, required providers match and the sharing grants are valid. Do not force statuses in storage or seed an approved taxpayer. Obtain it by completing the preceding public steps. Save redacted requests, result states, event counts, persisted reads and timings by journey.

**Status of this list against the code.** Two journeys below were written before later work changed what the product does, and their text now says what the code does. J03: approval activates the pack's mandatory types for the legal form at once (for a private or public company, income tax and PAYE), so only VAT and customs/excise wait as pending requests. JV: a filed return no longer stops at the registry. Filing assesses it and the ledger posts it, so the closing check is the posting, not its absence.

**Numbering.** This list is J01 to J17 and JV. The end-to-end tests in `test/e2e` are not numbered from it. Their names run from `TestJ09` to `TestJ53` and come from a longer list that is not in this repository and has not been reconstructed here, so a number from J18 upward has no entry in this pack, and the numbers that overlap this pack do not always mean the same journey (for example `TestJ15` is a rejection journey, closest to J05 here, and `TestJ17` is duplicate resolution, closest to J04 here, while J15 and J17 here are agent authority and liquidation). Do not infer a journey from a test number. [The journey test index](journey-test-index.md) lists every end-to-end test with the journey it walks and says where each registry journey is proved.

1. **J01 · Boot twice (R1, R2).** Start clean, initialise twice, confirm readiness and the fictional catalogues, then restart against the same database. Change one threshold into an impossible order and prove startup refusal. Restore it, remove database availability and check readiness again. Record clean build time, nonzero tests, coverage and gate outcome separately from service timing.
2. **J02 · One resident (R3, R4, R6, R8).** An applicant enters a non-trading individual without a contact and sees a field error on submit. Supply valid contact and proof, zero turnover and employees, no trade intent and no refund. Submit. Attempt self-approval and wrong-office approval. Both fail. The independent checker approves once and retries. Read one active TIN, Individual size, no compulsory types and the complete timeline. Check the TIN and all single-digit mutations. Restart and read the same TIN.
3. **J03 · One company, four choices (R3, R6, R7, R8, R11, R12).** Start a resident company in sector 4690 with 500,000 turnover, two employees, export intent and zero refund. Select all four types for completion. Get a company match. Verify after approval that the two types the pack lists as mandatory for a company (income tax and PAYE) are already active and that VAT and customs/excise remain pending requests, with Medium size and SME group. Approve and complete the two pending ones. Check that customs returns the TIN and the single window omits the name. No second taxpayer or alert appears.
4. **J04 · Duplicate attempts across offices (R4, R5, R6).** Race submissions for the same document across offices, then repeat for the same company number with different trading names. One reservation wins each race. Complete the winner and retry the loser. No private details leak. With a different number, change one character of the winner's long name. Expect a hold. Dismiss the possible match with evidence and verify an independent decision can proceed. Parallel distinct approvals must yield distinct valid identifiers.
5. **J05 · Reject, return and correct (R5, R6, R11).** Request corrections, edit and submit again. Reject with a recorded reason and verify no TIN or types. Submit a different application using the rejected evidence, confirm a review hold and withdraw it. Resubmit a corrected revision of the first application. Old check results cannot clear the new revision. Only an independent checker can approve. Read the entire decision chain including the superseded rejection.
6. **J06 · Amend without losing identity (R3, R6, R8, R13).** From one signed-in account start two edits on the same approved profile. Complete the first with a changed address and higher turnover. The stale second edit cannot overwrite it. Check prior and new segments, the same TIN and the revised profile. Attempt another owner's profile read and protected history read. Confirm both denials through the scoped auditor.
7. **J07 · Boundaries and future starts (R7, R8, R9).** Register economically active applicants on each side of the VAT thresholds. Prove voluntary election is required only in its band. Reject PAYE without employees. Approve VAT for a future day, ensure an overlapping application fails, advance the clock through two due runs and observe a single activation. Suspend that type and verify sibling eligibility, then reactivate and close it. Read history on both sides of the end date. Exercise each size threshold, sector floor, informal route and high-asset priority with separate profiles.
8. **J08 · Age, restrict and archive (R9, R13).** Leave an active record without qualifying changes for 364 days. View it, restart across day 365 and observe one automatic Dormant change. Verify loss of eligibility and independent reactivation with proof. Suspend and attempt an activation. Clear local pending work and deregister. Confirm no reuse, reactivation or active listing. In a separate case record confirmed death and observe closed types and history. Repeat on an organisation and expect refusal.
9. **J09 · Two light paths (R5, R10, R11, R12).** Issue a pass to an occasional resident trader and another to a non-resident. Confirm customs recognition, absence of domestic obligations and refusal of domestic types. Expire one across day 30, including a read before the job. Revoke a separate pass. Attempt an unrelated conversion and then convert the valid owner's pass with full proof. Observe one persistent party, a retired pass, a permanent TIN and no customs permission until type activation.
10. **J10 · Provider failure and recovery (R6, R11, R13).** Exercise civil mismatch, inactive company, missing bank match, timeout and malformed reply separately. Check no approval while held. Exhaust retries, restore the provider and start a reasoned new cycle. Resolve a simultaneous possible duplicate separately. Expire the bank basis before another attempt and observe zero outbound calls. Restore authority and verify successful clearance with recorded evidence.
11. **J11 · First import (R8, R11, R12).** Submit a newly incorporated importer with zero employees, zero turnover, a matching bank token and expected refund of 50,000. Select customs only. Approve and observe one alert with two reasons. Simulate lost acknowledgement, restart and observe one logical receipt. Activate customs and enquire before any trade. Both authorised channels indicate review with their own distinct permitted fields. Expire one grant, verify no disclosure to that recipient and keep the other working. Repeat with an older established business below the refund threshold and observe no alert.
12. **J12 · Account for every operation (R13, R14).** Follow the documentation as applicant, staff, service and auditor. Reconstruct one submission through all changes and reads, including a denial and an automatic job. Verify office attribution, stable pagination and absence of raw identity evidence from logs. Check contract coverage and that all journeys executed. Restart on a fresh database and repeat without a private checkout, external network or skipped checks. When the README self-score table exists, check that each row cites only journeys that passed in this run and that no row states a score.
13. **JV · One return (V1 to V3).** Register and activate VAT mid-month. Replay activation, find one matching first obligation and confirm early filing is refused. After month end try the wrong owner and missing amounts. Submit the worked credit case, retry, then try a different original. Confirm one persisted return and a fulfilled period after restart. Repeat independently with explicit nil and a positive net. Check what follows the filing: each filed return, the nil one included, is handed to the ledger and posted once, and the nil return posts a zero amount that moves no balance.
14. **J13 · Identifier editions (R4, S1).** On three blank test databases, boot with the default mod 11 edition and each test-only variant. Issue the vector serials and confirm the published results, then confirm every single-digit change fails. Confirm that Luhn accepts the swapped pair 09 and 90: this is a documented limit, not a defect. Boot a different algorithm, then a different width, against a database that holds issued TINs and expect refusal both times. Boot Luhn with a weight list and expect refusal.
15. **J14 · Public validity (S2, R7, R9, R13).** Without signing in, query four TINs: an active VAT company, an active non-trading individual (expect active with the name withheld), a dormant taxpayer and a valid never-issued TIN. The last two must get identical answers. Query a malformed TIN and a pass identifier and expect 422 with no lookup. Inspect every response for forbidden fields. Exceed the per-client limit, expect 429, advance the clock and recover. Disable Example 7, expect 503 and a withheld audit entry. As the auditor, find each lookup by consultation reference, marked anonymous.
16. **J15 · Agent acts, then loses authority (S3, R6, R7, R13).** A client grants a VAT-scoped practitioner mandate and the representative accepts. The representative proposes an address amendment. Self-completion fails and an independent checker completes it. History shows the representative as actor and the client as on-behalf party. The representative requests PAYE and tries a bank change. Both are refused. The client revokes. A submission one second later returns 403, and the earlier amendment keeps its attribution. Race a revocation against a submission and confirm exactly one order was committed. A separate mandate expires: read it before the daily job runs and confirm it already counts as expired. An unrelated principal names the client and is refused. So is a corporate officer offered to an individual client.
17. **J16 · Who controls the company (S4, R6, R6d, R12c).** Submit a company with owners of 25 and 20 percent and confirm it proceeds. Submit another with 24.99 and 20 percent and see completeness fail, then add a senior managing official with a reason and confirm it proceeds. Try 101 percent and a repeated person and expect named field errors. Approve, then amend to end one owner and add another, and read both versions as scoped staff. Query customs, the single window and the public lookup and confirm no owner data appears. Attempt another applicant's read and confirm the denial through the auditor.
18. **J17 · Liquidation and merger (S5, R9, R12c, S2, S3).** Liquidate an organisation that has a pending type request and an accepted mandate. The request is cancelled, types close, the mandate ends and the TIN is reserved. Reactivation and new types are refused, and the same flow on an individual is refused. Merge company A into active company B. Confirm the link on both histories, B unchanged, a restricted customs answer for A carrying B's Trader ID, and not active on the public lookup. A self-merger, a terminal successor, an individual successor and a maker-as-checker attempt each fail. Restart across the daily run and confirm the dormancy job ignores both terminal parties.

## 7. Provenance and handoff

**Suggested README wording for the planning stage**

> CivicLevy is a new open-source registry design informed by the author's earlier private OpenTax system. Before the event we studied registration behaviour, field meanings, validation, approval and test scenarios and described them in plain language. The project owner's international interoperability and data-quality brief supplied the shared trader identity, risk and lifecycle goals. The Republic of Example and all demonstration policies are fictional. Standards references describe intended mappings. They do not establish certification, regulatory compliance or endorsement.

**TADAT self-score (S6a).** Once the registry journeys pass, add the self-assessment table drafted in the stretch fold-in study. It maps built capabilities to TADAT performance outcome area 1 and links each row to passing journeys. It is a self-assessment of software capability, not a TADAT score. Official scores come only from TADAT assessments. Check every label marked unverified against the current TADAT Field Guide before publishing.

After creation, add a factual statement that all implementation and executable tests were written fresh during the event only if the event record supports it. List the actual tools used, including planning assistance, and the actual licence. The plan calls for Apache 2.0. Retain the plan's organiser eligibility check before using derived requirements. If disallowed, set this pack aside and independently respecify from permitted guidance. No event clearance or standards licence determination was performed here.

**What to carry forward.** Retain the distinction between a request and a live party, correction history, independent review, office and ownership checks, evidence requirements, date-aware activation, durable history and replay tests. The shared identifier, temporary pass, deterministic segmentation, verification holds, explicit dormancy and death states, limited exchanges and joint alert are target design choices. The numeric policies, time limits, two-person completion design, simplified type catalogue and single return are illustrative recommendations. They do not describe an existing national regime or mandatory WCO or ATAF policies.

**What to build.** Start with the critical path through R6c and prove it against a fresh database. Complete R6d and the remaining registry items before adding the stretch. Keep OpenTax files, private coordinates, fixtures, migrations, screenshots and this appendix outside the public project. The earlier extraction study helped identify boundaries and test ideas. Its import plan does not apply to this event. No source changes or production deployment are proposed for OpenTax.

---

