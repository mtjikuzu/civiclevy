# Taxpayer Registry coverage audit

This is a snapshot of [main at 96e356d](https://github.com/mtjikuzu/civiclevy/tree/96e356ddc2f057e08591663ebd68db96f9d4955f) against section 4 of the Registry PRD v1.2 (private, held outside this repository) and the [roadmap](roadmap-v1.2.md) before these additions. It covers the Republic of Example. Each numbered row is a behaviour. A and B are the two acceptance cases in source order. The single-TIN paragraph printed below the REG-003 heading belongs to REG-002. The displaced commissioner state and immutable-form error belong to REG-028 and REG-034.

**Done** links implementation and test assertions read on main. The review used the source and existing assertions without rerunning the product suite. Under precedence rule 4, a typed refusal, a dated version or an equivalent transaction can meet the requirement. For example, the [allocator design](https://github.com/mtjikuzu/civiclevy/pull/7) skips reserved serials, while the [reservation design](https://github.com/mtjikuzu/civiclevy/pull/8) can reject a conflict before the [review workflow](https://github.com/mtjikuzu/civiclevy/pull/10) can hold it. The latter leaves a gap. Later shipping reports often list checks only, so the linked code and tests determine the verdict.

**Planned** means the original 30 open items cover the behaviour. **Gap** means the original build and plan leave work, including a missing part of a compound case. The first IDs in its evidence point to the proposed follow-ups. **Excluded** cites the roadmap boundary. Cross-module cases are assessed through the registry instruction and the local consumer. Where a row says an event is queued, delivery is assessed separately.

## Identity and taxpayer classes

| PRD row | Behaviour or acceptance case | Status | Evidence and remaining work |
| --- | --- | --- | --- |
| REG-001.1 | One globally unique permanent TIN per taxpayer, even on concurrent completion or retry | Done | [internal/taxpayer/service.go](../internal/taxpayer/service.go) [TestParallelDistinctCompletionsProduceUniqueValidTINs](../internal/taxpayer/service_test.go#L295) [TestRetrySameSubjectReturnsPriorValue](../internal/taxpayer/service_test.go#L174) [TestDatabaseConstraintsEnforceOneTINPerSubject](../internal/taxpayer/service_test.go#L126) |
| REG-001.2 | No office, region, gender or form bits. Use a configurable mathematical check | Done | [internal/taxpayer/service.go](../internal/taxpayer/service.go) [internal/countrypack/checksum.go](../internal/countrypack/checksum.go) [TestAllocateWorkedSerialsAndSkipForbidden](../internal/taxpayer/service_test.go#L21) [TestLuhnVectors](../internal/countrypack/checksum_test.go#L54) [TestMod97Vectors](../internal/countrypack/checksum_test.go#L87). Only a serial enters the rule. |
| REG-001.3 | Never recycle a used serial after death, dissolution or deregistration | Done | [internal/taxpayer/service.go](../internal/taxpayer/service.go) [internal/registration/terminal_service.go](../internal/registration/terminal_service.go) [TestAllocateSkipsUsedValuesAndPreservesPriorAssignments](../internal/taxpayer/service_test.go#L83) [TestR9cConfirmedDeathCancelsPendingWorkClosesTypesAndArchivesIndividual](../internal/registration/r9c_test.go#L179) [TestE4dCase2IndependentApprovalFinalisesClosure](../internal/registration/e4d_test.go#L129) |
| REG-001.A | New approval produces the pack width, pattern and valid check digit without semantic codes | Done | [internal/registration/service.go](../internal/registration/service.go) [internal/taxpayer/service.go](../internal/taxpayer/service.go) [TestApproveTwiceWithSameIdempotencyKeyCreatesOnePartyTaxpayerTINAndDecision](../internal/registration/r6c_test.go#L11) checks 000000012 and validates it with the pack. |
| REG-001.B | Registration or import explicitly rejects reassignment of a deceased or deregistered TIN as forbidden reuse | Gap | E13g. The allocator skips taken values. E11c and E11d cover generic conflicts without this terminal claim case. |
| REG-002.1 | The domestic account and Customs use the same master TIN by default | Done | [internal/registration/type_service.go](../internal/registration/type_service.go) [internal/registration/enquiry_service.go](../internal/registration/enquiry_service.go) [TestR7bFullCompletionPersistsFourPendingRequests](../internal/registration/r7b_test.go#L32) [TestR12cCase1FullActiveCustomsMemberBothRecipients](../internal/registration/r12c_test.go#L155) checks the TIN as trader ID. |
| REG-002.2 | Optional one-to-one active external trader, EORI or importer code | Planned | E12e enforces uniqueness in both directions when enabled. E15a generalises the one-to-one link into typed secondary identifier kinds with history. |
| REG-002.A | Income tax plus importer or exporter approval synchronises the single TIN as primary Trader ID | Gap | E14v. R12c and E12e answer enquiries but do not push registration to Customs. |
| REG-002.B | Separate-code policy enforces both directions and exposes both identifiers through WCO Party | Gap | E14v adds the Party mapping to E12e's authorised dual-ID response. |
| REG-003.1 | Resident, non-resident and sole proprietor classes under natural persons | Planned | E12a extends both existing kinds by configured subtype. E12f adds name character and age bounds, E12g marital status with a spouse link, E12h secondary activity sectors and E12i a pack contact policy. |
| REG-003.2 | Private and public companies, close corporations, cooperatives, state enterprises, partnerships, trusts and estates | Planned | E12a covers these forms including company and trust rules. |
| REG-003.3 | Government, public, non-profit, exempt, diplomatic and international bodies, VAT and corporate groups with ISO 20275 mapping | Gap | E13a. E12a maps public and exempt entities, missions and groups but does not explicitly cover non-profit and charity subtypes. E13a also returns the identity document kinds allowed per subtype and nationality, a switch making the subtype mandatory, and an arrival date for non-nationals. |
| REG-003.A | Opening any subtype enforces only its required attributes, including trust roles versus company number and year end | Gap | E13a. E12a checks submission, leaving opening and conflicting generic requirements untested. E13a carries these pack rules in the opening schema. |
| REG-003.B | Additional sole proprietor trade names remain on one individual TIN | Planned | E7a adds a second alias, retains the first and preserves history. |
| REG-004.1 | Bind the individual to authoritative eID using tokenised or hashed references where required | Gap | E13h. registration/verification.go compares submitted facts against a civil service, without an eID link. E15b lets a verified person bind an account to an existing taxpayer. |
| REG-004.2 | Pre-fill verified name, birth date, gender, citizenship and vital status once | Gap | E13h. The civil request supplies only a subset and is outbound. |
| REG-004.A | An authenticated resident opens a read-only prefilled identity without manual document review | Gap | E13h. checksFor still requires local proof. |
| REG-004.B | A matched civil death feed flags estate or closure work and stops automated non-filer penalties | Gap | E13i. E4a handles an existing case. No inbound match or stop message is covered. |
| REG-005.1 | Versioned multi-hop ownership, control, parent and subsidiary graph | Planned | E7b, E7c and E7d combine dated links, control revisions and as-of traversal. |
| REG-005.2 | Recognise natural persons by share or voting threshold, inclusive default 25%, or effective control. Record PEP flags | Planned | E7c tests 25% against 24.99% and covers votes and control. The example pack sets 25%. |
| REG-005.3 | Capture directors, partners, shareholder profit and equity percentages and trust settlors, trustees, protectors and beneficiaries | Gap | E7e. E7c groups trust participants and leaves profit shares unspecified. E7e also applies a pack table per legal form for allowed roles, minimum role counts and statutory officers, and requires percentages on share-holding roles. |
| REG-005.4 | Export protected BODS 0.4 JSON entity, person and relationship statements | Planned | E7c specifies the scoped BODS export and checks both declared relationships. |
| REG-005.A | Entity or trust application rejects direct totals above 100%, flags all qualifying people and records the three statement kinds | Gap | E7e extends E7c's direct-share and approved revision rules to initial capture. E7e adds shortfall, disallowed-role and last-trustee checks at submission. |
| REG-005.B | Authorised officer or financial intelligence investigator sees effective indirect percentages | Gap | E7f. E7d computes and aggregates distinct paths for staff only. |
| REG-006.1 | Online-only simplified VAT or GST track for non-resident consumer digital and remote services and deemed marketplaces | Gap | E13j, E14z. registration/light_service.go issues temporary trader passes. |
| REG-006.2 | Default waiver of domestic address, bank and fiscal representative with pack overrides | Gap | E13j. Ordinary completeness and E12a do not define these waivers. |
| REG-006.A | Foreign settlement, corporate details and LEI or home TIN suffice for scoped issue within the default 48 hours of active processing | Gap | E13j, E13k, E13f. Record active time separately from waits for applicant evidence and legal advice. Neither light entry nor conversion measures this deadline. |
| REG-006.B | A simplified-only supplier owes only simplified VAT returns with CIT and PAYE suppressed | Gap | E13k, E13v. General tax choice has no supplier-only filter. |
| REG-007.1 | Embassy, mission, diplomat, international organisation and statutory charity or exempt profiles with accreditation number, dated immunity and scope | Gap | E13a. E10a covers dated accreditation and exemptions. Require the accreditation number and explicit charity subtype too. E10i to E10l add renewal, extension, suspension, revocation, expiry listing and special-status programme decisions on the same dated records. |
| REG-007.A | Valid accreditation on approval stores both dates and suppresses ordinary income filing | Planned | E10a tests a verified mission from 1 May to 1 August. E10i renews or extends the stored dates. |
| REG-007.B | Daily expiry without renewal suspends exemption and raises one review | Planned | E10a repeats the 1 August job and expects one task. E10i can restore the suspended exemption on renewal. E10j covers other status moves and E10k lists exemptions nearing expiry. |
| REG-008.1 | Store ISO alpha-2 residencies and foreign TINs with financial institution and active or passive NFE classifications | Gap | E11e adds code and class validation to E11a's residency pairs and CRS fields. |
| REG-008.2 | Store multinational ultimate-parent links and validate 20-character ISO 17442 LEIs with Mod 97-10 | Planned | E7b and E11a preserve parent metadata and reject a changed check digit. |
| REG-008.A | Validate LEI on save and optionally refresh GLEIF Level 1 and 2 information | Gap | E11e. E11a covers validation but no optional refresh through a local adapter. |
| REG-008.B | Multiple residencies export every active foreign TIN and country without loss | Planned | E11a exports two current pairs and omits the ended one. |

## Verification, obligations and channels

| PRD row | Behaviour or acceptance case | Status | Evidence and remaining work |
| --- | --- | --- | --- |
| REG-009.1 | Pluggable civil, company and bank ownership checks with pending results and retries | Done | [internal/registration/verification.go](../internal/registration/verification.go) [internal/registration/verification_recovery.go](../internal/registration/verification_recovery.go) [TestVerification](../internal/registration/verification_test.go#L63) [TestR11cPendingResultDeliveryIsIdempotent](../internal/registration/verification_recovery_test.go#L509) [TestR11cOutageRecovery](../internal/registration/verification_recovery_test.go#L98) |
| REG-009.2 | Also support synchronous and asynchronous ownership register, telecom and utility checks | Gap | E13l. checksFor enumerates only three recipients. |
| REG-009.3 | Allow officer documentary fallback when agencies are offline | Gap | E13n. Starting another verification cycle does not decide documentary proof. |
| REG-009.A | Incorporation number entry fetches verified name, date, status and directors within 3 seconds or queues a retry | Gap | E13m. The company adapter compares supplied fields on submission without fetching directors or status. |
| REG-009.B | Outage accepts submission and records a pending external check for retry | Done | [internal/registration/verification_recovery.go](../internal/registration/verification_recovery.go) [TestR11cOutageRecovery](../internal/registration/verification_recovery_test.go#L98). Held preserves the submitted revision and delays approval while attempts retry. |
| REG-010.1 | Check normalised national ID, passport plus issuer and company registration keys across offices before issue | Done | [internal/duplicate/service.go](../internal/duplicate/service.go) [internal/registration/service.go](../internal/registration/service.go) [TestPendingActiveAndArchivedRecordsBlockAcrossOffices](../internal/duplicate/service_test.go#L278) [TestReserveOrganisationAndDistinctAuthorisedIssuers](../internal/duplicate/service_test.go#L228) [TestRecheckAndApprovalExactCollisionPaths](../internal/duplicate/service_test.go#L668) |
| REG-010.2 | Check bank and LEI at submission and final review | Planned | E12b covers a dormant LEI, active bank and new match at approval. E12i adds normalised email and phone as advisory or blocking contact keys, and E15c signals parties that share a controlling person. |
| REG-010.3 | Configurable fuzzy and phonetic comparisons combine name, birth date and gender or legal and trading names with registration or trade number | Gap | E13c. E12c names corroboration without specifying these inputs or phonetic matching. E11d also clusters similar rows within a migration batch for independent resolution. |
| REG-010.A | Every active or dormant exact or above-threshold hit blocks issue and enters duplicate hold | Gap | E13b, E13c. reserveFailure rejects a reserved identity before a reviewable hold. E12b and E12c add other keys and score thresholds. |
| REG-010.B | A supervisor sees field scores side by side between the advisory and blocking thresholds | Planned | E12c explicitly compares 90 against 80 and 95 and retains field contributions. E13d also shows each candidate's registration status and next step to controllers. |
| REG-011.1 | Link active registrations to importer, registrar, procurement, mobile money, payment, platform, land and vehicle batches for discovery | Gap | E6d. E6c covers vendors and importers only. E6f warns when importers lack a required type. |
| REG-011.2 | Quarantine stale or invalid historical identities outside the active base | Planned | E6b, E6c and E11d route failed records into controlled review. E11g profiles register data quality. |
| REG-011.A | Material unmatched vendor or importer rows become ranked leads | Planned | E6c tests the 10,000 boundary and descending priority. |
| REG-011.B | Failed mandatory identity validation leaves migrants dormant and unverified without changing filing denominators | Planned | E6b isolates two of ten records and E11b excludes quarantine from the verified base. |
| REG-012.1 | Enrol, amend and terminate pack income, consumption, payroll, withholding, excise, turnover, environmental and customs types | Gap | E13q. countrypack/taxchoice.go and the pack cover four choices with customs and excise combined. E13q also declares prerequisites, companions and status limits per type, E15f persists validated type details, E15g versions them by date, E15h adds review tiers and E15i notifies owners of outcomes. |
| REG-012.2 | Optional FINs and provisional tax flags | Gap | E13q, E13r. Internal registration references alone do not supply these options. |
| REG-012.3 | Mandatory enrolment matrix by entity type | Gap | E13v. R7b creates pending selections on approval. |
| REG-012.4 | Distinguish voluntary and compulsory VAT thresholds | Done | [internal/countrypack/taxchoice.go](../internal/countrypack/taxchoice.go) [TestTaxChoiceVATEligibilityBoundaries](../internal/countrypack/taxchoice_test.go#L17) [TestR7aVATEligibilityThresholdsOnboardingAndLaterRequests](../internal/registration/r7a_test.go#L76) |
| REG-012.A | Corporate approval activates mandatory accounts, computes frequencies and sends Filing activation events | Gap | E13u, E13v. Explicit requests and later decisions do not ensure automatic activation. |
| REG-012.B | Below-compulsory voluntary VAT requires pack documents before supervisor approval | Gap | E13w. The current voluntary election flag does not check the evidence set. E13w extends the evidence guards to every enabled type. |
| REG-013.1 | Automatically assign configurable large, medium, small, micro and high-wealth bands | Done | [internal/countrypack/segmentation.go](../internal/countrypack/segmentation.go) [internal/registration/segmentation_service.go](../internal/registration/segmentation_service.go) [TestSegmentationSizeBoundariesWithoutTradeIntent](../internal/countrypack/segmentation_test.go#L24) [TestSegmentationHighAssetIndividualReceivesHNWI](../internal/countrypack/segmentation_test.go#L100) [TestR8bPersistsBothOutputDimensions](../internal/registration/r8b_test.go#L362) |
| REG-013.2 | Combine turnover, assets, tax paid, headcount and strategic sectors | Gap | E13x. EvaluateSegmentation lacks headcount and tax paid as combined inputs. E13x also applies minimum and maximum segments per subtype. |
| REG-013.3 | Re-evaluate annually with configurable cooling | Gap | E13y. registration/daily_service.go handles dormancy and due work without an annual segmentation run. |
| REG-013.A | Declared or assessed threshold crossing or strategic ISIC entry opens governed large-office reassignment | Gap | E13x, E13z. E2g and E5a cover the sector path but no assessed threshold producer. |
| REG-013.B | Require two consecutive years below the boundary before demotion when configured | Gap | E13y. A revision history alone does not count consecutive qualifying years. |
| REG-014.1 | Guard all taxpayer, type, application, maintenance, clearance and credential transitions | Gap | E3f, E4f, E14t, E14u. registration/model.go has state tables but ordinary type approval can skip case checks and E9 lacks a full transition contract. |
| REG-014.2 | Emit versioned events for every committed change to all subscribed modules | Gap | E1e, E14t, E14u. audit/history.go handles history transitions and internal/wiring/delivery.go registers one local receiver. |
| REG-014.A | Reject any illegal jump, including Draft directly to Deregistered, as a state error | Gap | E14u. The registration E1a negative test checks Draft to Completed only. Approval shortcuts still exist. |
| REG-014.B | Valid transition history and corresponding CloudEvent commit atomically in PostgreSQL | Done | [internal/audit/history.go](../internal/audit/history.go) [internal/outbox/outbox.go](../internal/outbox/outbox.go) [TestE1aWriteHistoryAppendsVersionedCloudEvent](../internal/audit/e1a_test.go#L73) [TestE1aConcurrentApprovalAndCompletionAppendTwoOrderedEvents](../internal/registration/e1a_test.go#L53) [TestE1aFailedCommitLeavesStateAndOutboxUnchanged](../internal/registration/e1a_test.go#L130) |
| REG-015.1 | One OpenAPI 3.1 registry backend | Done | [api/openapi.yaml](../api/openapi.yaml) [api/embed.go](../api/embed.go) [TestDocumentMatchesRunningService](../api/openapi_drift_test.go#L21) compares operations, schemas and permissions to the router. E12j limits open applications and create attempts. |
| REG-015.2 | Responsive WCAG 2.1 AA self-service portal | Gap | E14e, E14z. The guide and HTTP handlers do not render a portal. |
| REG-015.3 | Low-bandwidth mobile and USSD micro registration | Gap | E14f. R3 provides JSON drafts without either journey. |
| REG-015.4 | Offline assisted capture kit with a signed durable sync queue | Gap | E14g, E14h. Assisted requests currently need connectivity. |
| REG-015.A | Disconnected officer validates locally, encrypts and synchronises once on reconnect | Gap | E14g, E14h cover local rules, persistence and lost acknowledgements. |
| REG-015.B | Micro registration completes below 50 KB per screen without heavy scripting | Gap | E14f adds full journey and transfer-size checks. |
| REG-016.1 | Register practitioners, public and accounting officers, bookkeepers and trustees with required practice verification | Planned | E8a includes both successful and failed practice-number checks. E8e applies representative kind eligibility and per-client caps. E8f adds suspension and withdrawal of roles and unique practice numbers. |
| REG-016.2 | Grant, inspect, modify and revoke dated mandates restricted by action and type | Planned | E8b explicitly replaces scope by revocation and regrant. E8c checks each action. E8f ends open mandates when a role is withdrawn or a party reaches a terminal status. |
| REG-016.A | VAT and PAYE viewing and filing through 2027-12-31 cannot authorise bank or CIT changes | Planned | E8b and E8c enforce expiry, type and action and test both 403 denials. |
| REG-016.B | Self-service revocation invalidates existing delegated access within 5 seconds | Gap | E14z. E8c proves session denial after one second but does not supply the self-service portal. |
| REG-017.1 | Independent registration approval excludes contributors and other offices | Done | [internal/registration/service.go](../internal/registration/service.go) [TestDecisionIndependenceContributorAndCrossOfficeCheckerDenied](../internal/registration/r6b_test.go#L8) |
| REG-017.2 | Enforce four eyes on duplicate combinations, human Tier 2 decisions, all Tier 3 changes, force, suspension, closure and transfer | Gap | E13e, E14n, E3f, E4g. E6a, E5b and E10c cover their own decisions, not every contributor path. Contributors cannot approve. E12m claims and reassigns review work, E12n escalates overdue reviews, E14c requires a supervisor as independent checker at HIGH risk and E15h and E15j add review tiers and senior approval. |
| REG-017.3 | Combine jurisdiction and segment restrictions on reads and writes with explicit emergency grants | Gap | E14l, E14m. auth/auth.go and audit/timeline.go provide office and field controls without this exception. E12l routes applications by district and segment, and E14l masks protected fields on every staff read path. |
| REG-017.A | Deny and log an out-of-scope large dossier unless a valid audited emergency grant permits it | Gap | E14l, E14m. Office denial alone does not test segment or emergency access. |
| REG-017.B | A capturing officer cannot approve the same registration | Done | [internal/registration/service.go](../internal/registration/service.go) [internal/auth/auth.go](../internal/auth/auth.go) [TestDecisionIndependenceContributorAndCrossOfficeCheckerDenied](../internal/registration/r6b_test.go#L8) proves the forbidden self-decision through HTTP. |
| REG-018.1 | Deterministic pack risk assessment at registration | Done | [internal/countrypack/risk.go](../internal/countrypack/risk.go) [internal/registration/risk_service.go](../internal/registration/risk_service.go) [TestR12aRefundBoundaryImmediate](../internal/registration/r12a_test.go#L61) [TestR12aExactlyOneFinalOutcomePerRevision](../internal/registration/r12a_test.go#L235) |
| REG-018.2 | Pluggable machine-learning score | Excluded | Not in this backlog explicitly excludes machine-learning risk scoring. |
| REG-018.3 | Score high-risk edits, shared banks and unrelated addresses, disqualified or repeat debtor directors, young or risky owners and rapid refund-sector entry | Gap | E14a, E14b. Current refund and shell rules and an isolated shared-bank signal leave these inputs disconnected. |
| REG-018.4 | Send high-risk alerts to Compliance and Customs | Gap | E14c. registration/risk_delivery.go sends a joint review event without separate proof of both recipients. E14c also requires a supervisor-checker at HIGH risk and a read-only approval policy view. |
| REG-018.A | Shared bank plus a director linked to two liquidated debtors produces HIGH, mandatory pre-registration visit and Customs alert | Gap | E14b, E14c. The current review band imposes no site-visit gate. |
| REG-018.B | Supervisor can inspect every contributing rule factor | Gap | E14d. Stored review reasons do not show all scored inputs and weights. |
| REG-019.1 | Rate-limited public API and web verification by TIN or VAT number for active, suspended and deregistered status | Gap | E14i, E14k. The pack has a disclosure grant but api/openapi.yaml has no public validity operation. |
| REG-019.2 | For business and VAT lookups, show registered business name without birth date, address or bank information and return a signed consultation reference | Gap | E14i, E14j. Authorised trader enquiries are not public proofs. |
| REG-019.A | Buyer gets active VAT, business name, effective date and timestamped proof in under 200 ms | Gap | E14j adds the timed signed lookup to E14i. |
| REG-019.B | Individual public result contains only validity and status under pack privacy policy | Gap | E14i, E14k add the limited projection on both surfaces. Even after deregistration, omit dates and signed proof. |

## History, amendments and onboarding

| PRD row | Behaviour or acceptance case | Status | Evidence and remaining work |
| --- | --- | --- | --- |
| REG-020.1 | Reconstruct all attributes, addresses, bank, ownership and type history by effective interval and recording time | Gap | E2k, E14o. audit/timeline.go orders events and type_service.go supports dated membership, without a full two-time profile read. |
| REG-020.A | After two changes in five years, return the precise name, address and financial year end on 2024-06-30 | Gap | E14o adds an as-of projection, including corrections recorded later. |
| REG-020.B | Hash-chain every mutation with actor ID, role, channel, IP or device, timestamp, reason and both values | Gap | E2l, E14p, E14q. Append-only audit and selected protected diffs lack a complete chain and context. |
| REG-021.1 | Pack-configurable tiers with the highest changed tier controlling the request | Done | [internal/countrypack/tiers.go](../internal/countrypack/tiers.go) [internal/registration/tier_service.go](../internal/registration/tier_service.go) [TestProfileChangeTiersFallbackAndCustomPack](../internal/countrypack/tiers_test.go#L41) [TestE2eCase4TierAggregationUsesHighestFieldTierRegardlessOfOrder](../internal/registration/e2e_tier_test.go#L265) |
| REG-021.2 | Tier 1 direct phone, email, postal and correspondence changes with immediate out-of-band confirmation | Gap | E2i. The example pack lists phone, email and language only. E2n queues owner notices for approved, returned or rejected Tier 2 and Tier 3 amendments. |
| REG-021.3 | Tier 2 address, activity, branch and director changes clear on a definitive automated match or need independent review with documentary evidence after a failed or inconclusive check | Gap | E2m, E7e, E14n. The shipped path requires both a match and review and rejects failures outright. Branch and director paths are missing. |
| REG-021.4 | Tier 3 bank, legal name, year end, ownership and type changes require MFA, evidence and four eyes | Gap | E2i, E7e, E14n. Only bank is Tier 3 in the example pack. Year end is Tier 2. |
| REG-021.A | Verified Tier 1 contact change commits immediately without a queue and alerts both contacts | Done | [internal/registration/tier_service.go](../internal/registration/tier_service.go) [TestE2eCase1Tier1PhoneChangeCommitsWithoutReviewQueueAndAlertsBothContacts](../internal/registration/e2e_tier_test.go#L67) |
| REG-021.B | Bank edit enters review with configured ownership check and pending refunds held until verified | Done | [internal/registration/tier_service.go](../internal/registration/tier_service.go) [internal/registration/verification.go](../internal/registration/verification.go) [TestE2eCase3CombinedTier3PhoneAndBankChangeFlagsRefundsAndWaitsForVerificationAndApproval](../internal/registration/e2e_tier_test.go#L165) checks two pending payouts and excludes a paid one. |
| REG-022.1 | CLI and API anonymised active, dormant and deregistered totals by segment, ISIC, type, gender and age | Gap | E11f. E11b covers only available demographic bands. |
| REG-022.2 | Single-action POA 1 diagnostics | Planned | E11b specifies the same report through both interfaces. |
| REG-022.3 | Preflight and idempotent bulk migration through CLI and API | Planned | E11c and E11d share validation and resume an interrupted import without reassignments. |
| REG-022.A | Anonymous report includes active ratios, duplicate resolutions and third-party match rates | Planned | E11b checks 8 of 10 active, 75% cleared and 90% matched without personal identifiers. |
| REG-022.B | Malformed TINs and duplicate IDs in CSV or JSON give row errors without writes | Planned | E11c tests rows 2 and 4 in both formats and existing conflicts. |
| REG-023.1 | Owners and frontline officers save incomplete drafts and resume by reference | Done | [internal/party/service.go](../internal/party/service.go) [TestIndividualDraftJourney](../internal/party/core_test.go#L10) [TestOwnershipOfficeDutiesAndAudit](../internal/party/core_test.go#L279) exercise persisted self-service revisions and authorised assisted rereads. E12k keeps draft routing and applicant guidance current. |
| REG-023.2 | Attach digital and scanned evidence with SHA-256 integrity | Gap | E13o. A proof reference in party/model.go cannot verify uploaded bytes. E13o also screens type, size, signature and malware, E15d configures required evidence per party kind and action, and E15e covers verification, rejection and replacement. |
| REG-023.3 | Cancel an unsubmitted draft | Done | [internal/registration/service.go](../internal/registration/service.go) [TestSubmitWithdrawReturnRejectErrorAndValidationPaths](../internal/registration/flow_errors_test.go#L17) checks a fresh draft becomes Cancelled and rejects a repeat. |
| REG-023.4 | Issue a tamper-evident acknowledgement exactly once on submission | Gap | E13p. Write retry records do not provide a signed submission receipt. |
| REG-023.A | Officer saves a partial multi-page business application and resumes under one unique reference without loss | Gap | E13o. The assisted test uses an empty individual draft. E6b resumes imported corrections only. |
| REG-023.B | Reprint is logged and watermarked DUPLICATE COPY | Gap | E13p covers an explicit second print separately from transport replay. |
| REG-024.1 | Independent controller queue for every hold with all records side by side and exact conflicts highlighted | Gap | E13b, E13d. R6 has review and resolution but exact collisions can fail before queueing. |
| REG-024.2 | Audit distinct release, confirmed rejection or merge, and documentary send-back | Gap | E13e. E12c clears, E12d returns for evidence and duplicate/service.go blocks confirmed matches without completing rejection. |
| REG-024.A | Controller diff highlights matching identifiers, names, birth dates and trade numbers | Gap | E13c, E13d extend the E12c comparison beyond scored names. |
| REG-024.B | Justified distinct decision advances to supervisor with signed clearance | Gap | E13e. E12c records a reason and reviewer without a verifiable signature. |
| REG-025.1 | Supervisor pauses and routes statutory questions to a legal officer until written advice and attachments arrive | Planned | E12d describes the pause, evidence and independent return. |
| REG-025.2 | Bind the opinion and attachments immutably to approval | Gap | E13f. E12d retains audit history without specifying immutable attachment linkage across revisions. E13f also lets the referring supervisor withdraw an open referral and lets the pack list fields that need an opinion. |
| REG-025.A | Legal queue shows the case with paused processing and separate time on hold | Planned | E12d tests two processing hours and three on hold. Only the two active hours count towards the digital VAT limit. |
| REG-025.B | Returning advice notifies the supervisor and permanently links the opinion to the taxpayer dossier | Gap | E13f extends E12d notification and audit retention through completion. |
| REG-026.1 | Authorised compulsory registration of taxpayer or type with evidence, statutory source, retroactive date, supervisor and formal notice | Planned | E6a covers compulsory capture and independent approval for new and existing taxpayers. |
| REG-026.2 | Proceed without taxpayer consent on proven audit, customs or discovery liability | Gap | E6e makes the no-consent path and all evidence origins explicit beyond E6a. |
| REG-026.3 | Generate actual back-period returns in Filing | Excluded | Not in this backlog excludes work outside the registry. The instruction and simulated receipt remain in scope. |
| REG-026.A | Proven above-threshold unregistered business gets TIN and retroactive VAT account on approval with formal notice | Planned | E6a tests 600,000 from 1 April approved on 1 June. |
| REG-026.B | On activation Filing receives a back-period instruction strictly from the statutory date | Gap | E6e. E6a sends the start but does not test the first and preceding periods in a simulated consumer. |

## Periods, succession and structure

| PRD row | Behaviour or acceptance case | Status | Evidence and remaining work |
| --- | --- | --- | --- |
| REG-027.1 | Select commencement or approval for income tax | Gap | E13s. registration/type_service.go uses requested start and approval without a fiscal commencement policy. E13s also sets start-day alignment and forward horizons per type. |
| REG-027.2 | Set VAT or GST to the first day of month one or two after approval | Gap | E13t. The generic request window has no calendar choice. |
| REG-027.3 | Enforce statutory backdating ceilings with supervisor or commissioner exception | Gap | E13s. E6a covers compulsory dates only. |
| REG-027.4 | Set monthly, two-monthly, quarterly, semi-annual, annual and occasional frequencies | Gap | E13u. countrypack/taxchoice.go schedules monthly VAT. E10d covers exceptional VAT only. E13u also removes the silent monthly fallback and blocks activation when a scheduled type has no cadence. |
| REG-027.A | Mid-month VAT defaults to the first of next month and refuses unauthorised earlier dates except force | Gap | E13t tests 18 June, 1 July and the protected compulsory date. |
| REG-027.B | A lawful historical CIT start creates obligations from the commencement fiscal year | Gap | E13s sends the fiscal start to the Filing simulation. |
| REG-028.1 | Apply pack guards to standard cadence exceptions, including monthly exporter and seasonal non-regular requests | Gap | E10e extends E10d beyond VAT to seasonal and other accounts. E10h guards repeated and reverting frequency changes. |
| REG-028.A | Gated VAT recommendation waits in the commissioner queue without immediate change | Planned | E10d keeps the quarterly schedule pending the monthly exception. E10d also lets the owner propose and withdraw, holds one open change per registration and bars the recommender from the decision. |
| REG-028.B | Approved start changes only the next eligible unopened period | Planned | E10d tests June open and July unopened with the Filing message. |
| REG-029.1 | Issue, track, renew and revoke diplomatic and international organisation refund certificates linked to exempt profiles | Planned | E10a and E10b link accreditation to validity and renewal. |
| REG-029.2 | Record serial, validity, authorised signatories and quarterly or annual ceilings | Gap | E10g distinguishes ceiling periods where E10b only names pack ceilings. |
| REG-029.A | Approved embassy or diplomat gets verifiable start and expiry with active status visible to Refunds | Planned | E10b tests a signed mission certificate active on 30 June and expired on 1 July. |
| REG-029.B | Accreditation revocation immediately revokes the current certificate | Planned | E10b checks 15 May after renewal and keeps the predecessor invalid. |
| REG-030.1 | Link successor and predecessor with TIN, both names, FIN, date, value, going concern and acquisition, merger, demerger, incorporation or inheritance | Gap | E10f, E13r. E10c names a single name, type reference and generic kind. |
| REG-030.A | Validate and link a going-concern purchase and alert Compliance for unpaid predecessor debt | Planned | E10c tests the 1 May acquisition and alert. E10c also locks name, company number and legal form on the predecessor after approval. |
| REG-030.B | A merger makes the absorbed taxpayer Merged with an immutable survivor pointer | Planned | E10c keeps the second TIN and permanent link after independent approval. |
| REG-031.1 | Allow repeated branches under one TIN with location, address, district, contact and activity, plus multiple trading names | Planned | E7a stores branches and names on approved revisions, with no fixed count in the model described. E7g gives branches stable references, an opening date and a dated lifecycle with one main establishment. |
| REG-031.2 | Support optional per-branch payroll and VAT sub-accounts | Gap | E13r. E7a stores an optional reference without establishing branch accounts. |
| REG-031.3 | Dated domestic and foreign head office and parent links and VAT group membership | Planned | E7b retains relationships and tests ending one membership. |
| REG-031.A | All 25 retail outlets retain address and activity under one corporate TIN | Planned | E7a tests 25 distinct outlets with a single master. |
| REG-031.B | Foreign subsidiary retains parent TIN, ISO country and LEI | Planned | E7b tests the foreign identifier, country and 20-character LEI. |

## Maintenance controls

| PRD row | Behaviour or acceptance case | Status | Evidence and remaining work |
| --- | --- | --- | --- |
| REG-032.1 | Exclusive taxpayer or independent account reservations across maintenance, suspension, closure and transfer | Gap | E5f. Separate amendment and case checks do not establish cross-workflow exclusion. pendingDeregistrationCaseForTaxType even selects by type code alone. |
| REG-032.2 | Allow emergency Tier 1 contacts only where pack permits | Gap | E2h, E5f. E2a has no contact exception. |
| REG-032.A | Concurrent master edit returns 409 and active request ID | Done | [internal/registration/service.go](../internal/registration/service.go) [TestE2aConcurrentAmendmentSubmissionReservesOneOpenRequest](../internal/registration/e2a_test.go#L72) checks two contenders against revision 4. E2n refuses an unchanged amendment before any reservation exists. |
| REG-032.B | Approval, rejection or withdrawal releases the maintenance reservation atomically | Done | [internal/registration/service.go](../internal/registration/service.go) [TestE2aReservationRelease](../internal/registration/e2a_test.go#L165) [TestE2aReservationRollback](../internal/registration/e2a_test.go#L236) |
| REG-033.1 | Persist protected per-entity field paths and old and new values for proposed amendments | Done | [internal/registration/change_service.go](../internal/registration/change_service.go) [internal/registration/change_store.go](../internal/registration/change_store.go) [TestE2bCase1OnlyChangedFieldsShownWithEvidence](../internal/registration/e2b_test.go#L104) [TestE2bIdempotencyUniquenessAndImmutability](../internal/registration/e2b_test.go#L371). The profile path and revision identify the entity. E2n refuses an amendment that differs from its base in no field. |
| REG-033.2 | Supervisor sees a focused side-by-side comparison | Gap | E14r. E2b expressly omits staff screens. |
| REG-033.A | Three changes among 60 corporate fields appear as three UI and API pairs with attachments | Gap | E14r. The API test checks three changes against at least 25 fields and proof references only. |
| REG-033.B | Approved immutable changes link directly to the historical version | Done | [internal/registration/change_service.go](../internal/registration/change_service.go) [TestE2bCase2HistoricalDifferencesSurviveLaterRevisions](../internal/registration/e2b_test.go#L224) [TestE2bApprovalLinkageDoesNotDisturbEarlierLink](../internal/registration/e2b_test.go#L620) |
| REG-034.1 | Pack prohibitions for trusts, diplomats, missions, international organisations and government require closure and fresh registration | Gap | E13a. E2c uses a test matrix with a trust. The shipped example pack has company and cooperative only. |
| REG-034.2 | Block otherwise permitted changes while obsolete types remain open | Done | [internal/registration/legalform.go](../internal/registration/legalform.go) [TestE2cCase3ApprovalGuardRejectsNewlyOpenTaxType](../internal/registration/e2c_test.go#L239) |
| REG-034.A | Trust to private company produces an immutable-form refusal | Done | [internal/registration/legalform.go](../internal/registration/legalform.go) [TestE2cCase1ProhibitedTransitionOnSubmission](../internal/registration/e2c_test.go#L130) checks both forms and the pack rule in the typed error. |
| REG-034.B | Permitted change waits for formal closure of an ineligible active type | Done | [internal/registration/legalform.go](../internal/registration/legalform.go) [TestE2cCase2InvalidatesActiveTaxTypeSubmissionBeforeAndAfterClose](../internal/registration/e2c_test.go#L178) |
| REG-035.1 | Lock active verified document type and number. Require authenticated statutory event, evidence and renewed screening | Done | [internal/registration/replacement_model.go](../internal/registration/replacement_model.go) [internal/registration/replacement_service.go](../internal/registration/replacement_service.go) [TestReplacementDocument_GuardsRejectUnauthenticatedAndMissingEvidence](../internal/registration/e2d_test.go#L278) [TestReplacementDocument_DuplicateScreeningHitPreventsSwap](../internal/registration/e2d_test.go#L314) |
| REG-035.A | Changing a verified ID digit without citizenship or civil correction authority is rejected | Done | [internal/registration/replacement_service.go](../internal/registration/replacement_service.go) [TestReplacementDocument_OneDigitChangeWithoutCorrectionEventFails](../internal/registration/e2d_test.go#L106) |
| REG-035.B | Citizenship change screens the national ID and archives the passport | Done | [internal/registration/replacement_service.go](../internal/registration/replacement_service.go) [TestReplacementDocument_DocumentedCitizenshipChangeSwapsAfterScreeningAndReview](../internal/registration/e2d_test.go#L262) |
| REG-036.1 | Unmandated walk-in requires uploaded representative ID and power of attorney | Gap | E13o. registration/authority_service.go checks proof tokens but not uploaded evidence. |
| REG-036.2 | Bank additions and edits require explicit signed authority | Gap | E8d. normalizeWalkInAuthority accepts a boolean or reference without checking a live grant. E8c excludes bank edits. E2p keeps a verified refund account when a bank reference is removed. |
| REG-036.3 | Shared accounts across TINs require a flag, letter and elevated risk score | Gap | E14a, E14b. E2f records the signal on amendments without scoring or covering initial capture. |
| REG-036.A | No active high-privilege mandate makes walk-in bank fields read-only | Gap | E8d, E14r. Existing server refusal does not lock displayed controls or validate revocation. |
| REG-036.B | Saving an account active on another TIN flags sharing, demands confirmation and emits a risk signal | Done | [internal/registration/authority_bank.go](../internal/registration/authority_bank.go) [TestE2fCase2SharedBankReference](../internal/registration/e2f_test.go#L335) verifies persistence, single emission and clearance. |
| REG-037.1 | Queue financial year end changes atomically with approval for Filing | Done | [internal/registration/followup.go](../internal/registration/followup.go) [TestE2gCase1YearEndMoveQueuesTransitionalYearEndChange](../internal/registration/e2g_test.go#L52) [TestE2gFailedApprovalRollsBackQueuedFollowUp](../internal/registration/e2g_test.go#L185) |
| REG-037.2 | Trigger strategic ISIC transfer and printed-field replacement requests on approval | Done | [internal/registration/followup.go](../internal/registration/followup.go) [TestE2gCase2ReplayQueuesOneTransferAndOneCertificateReplacement](../internal/registration/e2g_test.go#L87) [TestE2gCase3RejectionQueuesNothing](../internal/registration/e2g_test.go#L127) |
| REG-037.3 | Automatically supersede the old printed credential with a fresh W3C VC 2.0 | Planned | E9a and E9b sign and process printed-field replacements, checking one serial and the old revocation bit. |
| REG-037.A | February 28 to December 31 reaches Filing atomically for the transitional stub | Gap | E2j. E2g persists both dates in outbound requests without proving receipt. E2o bounds the transitional period by a pack maximum in months. |
| REG-037.B | Approved strategic sector entry opens a large-office transfer case | Planned | E5a consumes the queued promotion twice with one case and target office. |

## Suspension and reinstatement

| PRD row | Behaviour or acceptance case | Status | Evidence and remaining work |
| --- | --- | --- | --- |
| REG-038.1 | Taxpayer requests a temporary halt and Filing prepares missing pre-populated returns through the proposed date | Gap | E3e. authorizeTypeStatusProposer admits owners for reinstatement only. registration/filing.go reads seeded returns. |
| REG-038.2 | Monitor completion with configurable reminder and automatic cancellation, default days 7 and 15 | Done | [internal/registration/suspension_monitor.go](../internal/registration/suspension_monitor.go) [TestE3aPackConfiguresSuspensionMonitorTimers](../internal/countrypack/e3a_test.go#L8) [TestE3aAllReturnsSatisfiedBeforeDay15ClosesMonitorWithoutCancellation](../internal/registration/e3a_test.go#L262) |
| REG-038.A | Acknowledgement lists outstanding prerequisites and starts day 7 timer | Done | [internal/registration/suspension_monitor.go](../internal/registration/suspension_monitor.go) [TestE3aCase1OutstandingReturnsShownAndDay7ReminderScheduled](../internal/registration/e3a_test.go#L59) checks two items and both deadlines. |
| REG-038.B | Still missing on day 15 cancels automatically and sends one cancellation notice | Done | [internal/registration/suspension_monitor.go](../internal/registration/suspension_monitor.go) [internal/registration/daily_service.go](../internal/registration/daily_service.go) [TestE3aCase2DailyRunsDay7And15SendOneReminderAndOneCancellation](../internal/registration/e3a_test.go#L120) |
| REG-039.1 | Supervisor initiation opens governed pending suspension and cannot bypass clearance | Gap | E3f. OpenSuspensionCase exists separately. approvePendingTypeStatus can transition without opening one. E3j starts an approved suspension on a future date. |
| REG-039.2 | Pending case blocks maintenance and transfers while allowing revised returns and payments | Done | [internal/registration/suspension_case_service.go](../internal/registration/suspension_case_service.go) [TestE3bPendingCaseLocksMaintenanceAndTransferAllowsCorrectionsAndPayments](../internal/registration/e3b_test.go#L519) |
| REG-039.3 | Check unclosed cases and prevent final approval on failure | Done | [internal/registration/suspension_case_service.go](../internal/registration/suspension_case_service.go) [TestE3bApprovalRefusals](../internal/registration/e3b_test.go#L463) [TestE3bCase3HappyPathSuspendsOnlyTarget](../internal/registration/e3b_test.go#L317) |
| REG-039.4 | Task the return officer for unposted returns and escalate automatically after two business days | Gap | E3g. evaluateUnpostedReturnsCheck handles manager escalation on evaluation, without initial officer routing or scheduled case checks. |
| REG-039.5 | Check balances, route credit to Accounting and unpaid debit to Enforcement on day 30 | Done | [internal/registration/suspension_case_service.go](../internal/registration/suspension_case_service.go) [TestE3bBalanceRouting](../internal/registration/e3b_test.go#L600) [TestE3bDebitDay29NoEnforcement](../internal/registration/e3b_test.go#L296) [TestE3bCase2UnpaidDebitDrivesEnforcementAndKeepsTypePending](../internal/registration/e3b_test.go#L250) |
| REG-039.6 | Send payment notice to start the debit timer | Gap | E3g. The debit test supplies an existing payment notice date. |
| REG-039.7 | Lock the account for a separate final approval, notify owner and pause future filing | Done | [internal/registration/suspension_case_service.go](../internal/registration/suspension_case_service.go) [TestE3bSameActorCannotBeFinalChecker](../internal/registration/e3b_test.go#L428) [TestE3bExecutionAtomicity](../internal/registration/e3b_test.go#L655) [TestE3bCase3HappyPathSuspendsOnlyTarget](../internal/registration/e3b_test.go#L317) |
| REG-039.A | Pending suspension escalates an unposted return to the processing manager after two business days without manual evaluation | Gap | E3g. E3b tests the boundary via an explicit evaluation. The daily run does not invoke it. |
| REG-039.B | With all gates passed, independent final approval suspends just the target and Filing receives a pause | Done | [internal/registration/suspension_case_service.go](../internal/registration/suspension_case_service.go) [TestE3bCase3HappyPathSuspendsOnlyTarget](../internal/registration/e3b_test.go#L317) checks the local Filing adapter. |
| REG-040.1 | Reason-specific expiry ceilings including 36 months study and 6 seasonal | Done | [internal/registration/suspension_expiry_model.go](../internal/registration/suspension_expiry_model.go) [internal/countrypack/packs/republic-of-example.json](../internal/countrypack/packs/republic-of-example.json) [TestE3cPackConfiguresSuspensionExpiryPolicy](../internal/countrypack/e3c_test.go#L8) [TestE3cCase1StudyLeaveBeyondLimitRefused](../internal/registration/e3c_test.go#L113) [TestE3cCase4StudyLeaveExactlyAtLimitAccepted](../internal/registration/e3c_test.go#L128) |
| REG-040.2 | Daily advance warning to owner and officer with configurable 30-day lead, extensions need fresh evidence | Done | [internal/registration/suspension_expiry.go](../internal/registration/suspension_expiry.go) [TestE3cCase2And8PreExpiryWarningAndReviewTaskIdempotent](../internal/registration/e3c_test.go#L196) [TestE3cCase12CustomPackLeadTimeIsHonoured](../internal/registration/e3c_test.go#L416) [TestE3cCase5And6ExtensionEvidenceAndEndDate](../internal/registration/e3c_test.go#L145) |
| REG-040.3 | Offer reactivation, evidenced extension or closure from review | Gap | E3h. The queue and extension methods lack corresponding officer routes in registration/handler.go. |
| REG-040.A | 30 days before study leave expires the owner receives a reactivation notice and the officer gets a task | Done | [Daily monitor](../internal/registration/suspension_expiry.go#L117) [Study leave warning and task](../internal/registration/e3c_test.go#L196) [No warning with 31 days left](../internal/registration/e3c_test.go#L231). The configured lead applies regardless of leave length. |
| REG-040.B | At expiry without extension or deregistration, flag for review or reactivate according to policy | Done | [internal/registration/suspension_expiry.go](../internal/registration/suspension_expiry.go) [TestE3cCase3ExpiryFlagsSuspendedTypeForReview](../internal/registration/e3c_test.go#L253). The example uses the review option. |
| REG-041.1 | Owner or authority requests resumption with supervisor approval and current address and bank checks | Done | [internal/registration/type_service.go](../internal/registration/type_service.go) [internal/registration/reinstatement.go](../internal/registration/reinstatement.go) [TestE3dRequestsShareDecisionEffects](../internal/registration/e3d_test.go#L529) [TestE3dReactivationEvidenceRejections](../internal/registration/e3d_test.go#L351) [TestE3dCase1StaleBankEvidenceBlocksReactivation](../internal/registration/e3d_test.go#L192) |
| REG-041.2 | Commit the effective date with a Filing resumption event | Done | [internal/registration/type_service.go](../internal/registration/type_service.go) [internal/outbox/outbox.go](../internal/outbox/outbox.go) [TestE3dCase2ApprovalQueuesEffectiveDatedEventsAndReplayIsIdempotent](../internal/registration/e3d_test.go#L228) [TestE3dOutboxFailureRollsBackReactivation](../internal/registration/e3d_test.go#L426) |
| REG-041.A | VAT becomes active and Filing resumes from the approved period without duplicate history | Gap | E3i. E3d verifies a single event, without checking the simulated schedule. |
| REG-041.B | Reinstatement issues an updated W3C type certificate | Planned | E9a and E9b sign type credentials and process reactivation replacements. |

## Closure and transfer

| PRD row | Behaviour or acceptance case | Status | Evidence and remaining work |
| --- | --- | --- | --- |
| REG-042.1 | Before master or compulsory type closure verify death, dissolution, liquidation, permanent emigration or below-threshold cessation via authority or proof | Gap | E4e, E4f. deregistration_grounds_model.go accepts a caller confirmation and has three generic grounds on parent cases only. E4l adds duplicate-record and administrative closure grounds. |
| REG-042.A | Liquidation without register confirmation mandates a liquidator certificate | Done | [internal/registration/deregistration_grounds_service.go](../internal/registration/deregistration_grounds_service.go) [TestE4aCase1MissingLiquidator](../internal/registration/deregistration_grounds_test.go#L65) checks missing proof, refusal, recapture and successful approval. |
| REG-042.B | Confirmed civil death links supplied executor details to the same case | Done | [internal/registration/deregistration_grounds_model.go](../internal/registration/deregistration_grounds_model.go) [internal/registration/deregistration_grounds_service.go](../internal/registration/deregistration_grounds_service.go) [TestE4aCase2ConfirmedDeath](../internal/registration/deregistration_grounds_test.go#L207) checks the executor, TIN and date on repeated confirmation. The trusted feed is separate under REG-004. |
| REG-043.1 | Queue a transactional truncate instruction on parent case opening to cancel future periods and cut the active monthly period at cessation | Done | [internal/registration/deregistration_filing_service.go](../internal/registration/deregistration_filing_service.go) [internal/registration/deregistration_filing_adapter.go](../internal/registration/deregistration_filing_adapter.go) [TestE4bCase1CommitRequestsFinalPeriodAndLocksTarget](../internal/registration/e4b_test.go#L95) |
| REG-043.2 | Cover all cadences, type-only cases and all missing intervening periods with due date current day plus pack days, default 10 | Gap | E4f, E4h, E14s. buildFilingPeriodTarget accepts monthly only, creates one return and adds days to cessation. |
| REG-043.A | Monthly VAT closing 18 June that day cancels July onward and issues June 1 to 18 due June 28 | Done | [internal/registration/deregistration_filing_model.go](../internal/registration/deregistration_filing_model.go) [TestE4bCase1CommitRequestsFinalPeriodAndLocksTarget](../internal/registration/e4b_test.go#L95) verifies all dates and the missing return on the Filing instruction. |
| REG-043.B | Withdrawal or rejection restores the schedule through Filing | Done | [internal/registration/deregistration_filing_service.go](../internal/registration/deregistration_filing_service.go) [TestE4bCase2WithdrawalRestoresTargetIdempotently](../internal/registration/e4b_test.go#L168) [TestE4bRejectionRestoresTargetAndReleasesLock](../internal/registration/e4b_test.go#L222) |
| REG-044.1 | Require all three gates before every taxpayer or tax-type deregistration | Gap | E4f, E4g. Parent approval enforces clearance, but the ordinary type close in registration/type_service.go goes directly to approval. |
| REG-044.2 | Open Audit, Objections and Enforcement cases task their owners and recheck daily | Done | [internal/registration/deregistration_clearance_service.go](../internal/registration/deregistration_clearance_service.go) [internal/registration/daily_service.go](../internal/registration/daily_service.go) [TestE4cGateIsolationAndIdempotentReruns](../internal/registration/e4c_test.go#L304) [TestE4cCase1OpenAuditAndDebitRouteSeparatelyAndBlockClosure](../internal/registration/e4c_test.go#L110) |
| REG-044.3 | Check all final returns filed and posted, notify the taxpayer and task return officers | Gap | E4i. evaluateDeregistrationReturnsTx records the officer task and escalation without the owner notice. E4k requires a verified payout account before closing with a credit. |
| REG-044.4 | Zero passes, credit tasks Accounting, debit sends statement and payment request with pack tolerance or collection routing | Done | [internal/registration/deregistration_clearance_service.go](../internal/registration/deregistration_clearance_service.go) [TestE4cBalanceToleranceUsesPackPolicyAndCurrency](../internal/registration/e4c_test.go#L376) [TestE4cCase1OpenAuditAndDebitRouteSeparatelyAndBlockClosure](../internal/registration/e4c_test.go#L110) [TestE4cCase2CreditRefundConfirmationClearsBalanceGateWithoutSecondTask](../internal/registration/e4c_test.go#L178) |
| REG-044.A | Open audit plus VAT debit blocks closure, tasks Audit and Collections and sends a statement | Done | [internal/registration/deregistration_clearance_service.go](../internal/registration/deregistration_clearance_service.go) [TestE4cCase1OpenAuditAndDebitRouteSeparatelyAndBlockClosure](../internal/registration/e4c_test.go#L110) |
| REG-044.B | Credit alone requests refund and permits completion after settlement | Done | [internal/registration/deregistration_clearance_service.go](../internal/registration/deregistration_clearance_service.go) [TestE4cCase2CreditRefundConfirmationClearsBalanceGateWithoutSecondTask](../internal/registration/e4c_test.go#L178) uses the confirmed-refund option. |
| REG-045.1 | Lock the taxpayer or target account pending clearance across all conflicting operations | Gap | E4f, E5f. E4b guards scheduled accounts on parent cases without a common reservation across workflows. E4j lets owners request whole-taxpayer closure, and E4l sends back and holds closure cases. |
| REG-045.2 | Officer submission and independent supervisor approval against current gates for taxpayer closure | Done | [internal/registration/parent_service.go](../internal/registration/parent_service.go) [internal/registration/deregistration_closure.go](../internal/registration/deregistration_closure.go) [TestE4dCase1SubmittingOfficerCannotSelfApprove](../internal/registration/e4d_test.go#L72) [TestE4dApprovalRejectsStaleExpiredClearance](../internal/registration/e4d_test.go#L213) |
| REG-045.3 | Apply terminal deregistered, deceased, liquidated or merged outcomes and protect type-only decisions | Gap | E4e, E4g. Parent closure supports deregistration and death. E10c adds merger but liquidation evidence currently ends in ordinary deregistration. |
| REG-045.4 | Revoke all active taxpayer credentials immediately via Bitstring Status List | Planned | E9b checks two credentials before delivery retries. |
| REG-045.5 | Keep the taxpayer archive and full history read-only for statutory retention, default ten years | Done | [internal/registration/deregistration_closure.go](../internal/registration/deregistration_closure.go) [TestE4dCase3ReadOnlyRetentionAndAuditorLookupAfterNineYears](../internal/registration/e4d_test.go#L380) [TestE4dCase2IndependentApprovalFinalisesClosure](../internal/registration/e4d_test.go#L129) |
| REG-045.6 | Issue a formal deregistration certificate and retain account-specific archives | Gap | E4g, E9f. E4d queues a certificate and E9b signs the notice only. |
| REG-045.A | Passed gates and independent approval commit Deregistered, invalidate all existing credentials and dispatch a notice | Done | [internal/registration/deregistration_closure.go](../internal/registration/deregistration_closure.go) [internal/credential/credential.go](../internal/credential/credential.go) [TestE4dCase2IndependentApprovalFinalisesClosure](../internal/registration/e4d_test.go#L129) checks invalidation and the transactional notice. Public status list publication is separate. |
| REG-045.B | Public lookup shows Deregistered with the cessation date only for business and VAT lookups | Gap | E14i, E14k. The existing archival read is scoped to staff. Individuals receive only validity and status. |
| REG-046.1 | Owner relocation and authority segment transfers including promotion and demotion | Planned | E5a accepts moves, officer segment changes and automatic recommendations. |
| REG-046.2 | Verify physical or business address before opening via district or business registry | Planned | E5a tests a verified move and no reservation for a failed check. |
| REG-046.A | Validate a new district polygon for headquarters and route to losing supervisor | Gap | E5d. E5a names a district check but no geometry or explicit supervisor on initiation. |
| REG-046.B | Automatic promotion opens one case prefilled with the configured large office and segment | Planned | E5a exercises duplicate promotion deliveries. |
| REG-047.1 | Pending transfer locks conflicting work and checks unclosed cases and unposted returns | Planned | E5a and E5b reserve the target and block either failed check. E5i blocks handover on overdue unfiled periods. |
| REG-047.2 | Losing supervisor hands off the digital dossier and attachments immediately, then receiving office must sign | Planned | E5b limits access until transfer. E5c rejects sending-office acceptance. E5g applies the verified relocation address on acceptance, and E5h withdraws or rejects a pending transfer. |
| REG-047.3 | Optional physical archive barcode cannot delay digital handover | Gap | E5e. E5b excludes physical records. |
| REG-047.A | Sending approval sets Transferred and immediately puts the dossier and evidence in the acceptance queue | Planned | E5b tests one receiving-office task with evidence references. |
| REG-047.B | Acceptance changes home office, restores Active and reissues on address change | Planned | E5c queues one replacement on replay. E9b explicitly consumes transfer replacements. |

## Credentials and exchange

| PRD row | Behaviour or acceptance case | Status | Evidence and remaining work |
| --- | --- | --- | --- |
| REG-048.1 | Sign registration and type credentials as W3C VC 2.0 with Ed25519 JOSE proofs | Planned | E9a verifies offline signatures and detects an altered VAT effective date. E9g reminds owners before a credential lapses. |
| REG-048.2 | Provide accessible PDFs and signed credentials with QR for registration, types, diplomatic refunds and deregistration notices | Gap | E9f, E10g. E9d covers the common renderer but E10b does not require its use and E9b only signs the closure notice. E9d also lets owners reprint the current certificate with the same serial. |
| REG-048.3 | Support offline QR verification as well as live Bitstring Status List 1.0 checks | Gap | E9e. E9a verifies an available payload offline. E9c encodes only a link. |
| REG-048.A | Completion or a printed-field change signs a VC, embeds QR in PDF and revokes the superseded bit | Planned | E9a through E9d cover issuance, replacement, bit change, scannable link and readable document. |
| REG-048.B | Third-party scan confirms authenticity and real-time revocation without a manual call | Planned | E9b and E9c separate valid signatures from current status for two serials. |
| REG-049.1 | PostgreSQL transactional outbox with versioned CloudEvents 1.0 | Done | [internal/audit/history.go](../internal/audit/history.go) [internal/outbox/outbox.go](../internal/outbox/outbox.go) [TestNewEventBuildsVersionedCloudEventEnvelope](../internal/outbox/outbox_test.go#L65) [TestAppendTransitionRollsBackWithTransaction](../internal/outbox/outbox_test.go#L192) |
| REG-049.2 | Deliver standard task notices to Filing, Accounting, Refunds, Audit and Enforcement | Gap | E1d, E1e, E4i. clearance/service.go writes task notices and the dispatcher uses a generic local destination. A notice row alone does not prove delivery. E1f to E1i render, track, print and recover owner notices, and E12n escalates overdue registration reviews. |
| REG-049.3 | Idempotent task keys and timed escalation of overdue work | Done | [internal/clearance/service.go](../internal/clearance/service.go) [internal/clearance/escalation.go](../internal/clearance/escalation.go) [TestE1cCase1RetriedCommitRoutesOneLinkedRefundTask](../internal/clearance/service_test.go#L40) [TestE1cCase2DailyJobEscalatesOnlyUnacknowledgedTaskOnceAtDeadline](../internal/clearance/escalation_test.go#L16) |
| REG-049.4 | Ordered retries, acknowledgement deduplication and recoverable dead letters | Done | [internal/delivery/dispatcher.go](../internal/delivery/dispatcher.go) [internal/delivery/store.go](../internal/delivery/store.go) [TestLostAcknowledgementDuplicateAppliedOnce](../internal/delivery/delivery_test.go#L197) [TestRecoveryRequeueDeadLetteredEventLetsOrderKeyDrainInOrder](../internal/delivery/delivery_test.go#L474) E1i adds delivery status reads and a separately permissioned requeue. |
| REG-049.A | Credit gate commits a refund clearance event with the case and retries until Accounting acknowledges | Gap | E4i, E1d. The linked refund request is stored, but the original task lacks an acknowledged outbox delivery path. |
| REG-049.B | After downtime restore order without losing updates | Done | [internal/delivery/dispatcher.go](../internal/delivery/dispatcher.go) [internal/delivery/receiver.go](../internal/delivery/receiver.go) [TestOrderRestoredAfterOutageAndRestart](../internal/delivery/delivery_test.go#L137) [TestDuplicateDeliveryOfAppliedEventReturnsAckWithoutReapplicationAfterRestart](../internal/delivery/delivery_test.go#L701) |
| REG-050.1 | Exchange trader master, status and importer or exporter roles in both directions | Gap | E14v, E14w. registration/enquiry_service.go answers requests without inbound reconciliation or proactive updates. E6f warns when importers lack a required type. |
| REG-050.2 | Synchronise AEO tiers and broker mandates in both directions | Gap | E14x. Pack broker roles and E8 permissions alone do not exchange grants or trusted tiers. |
| REG-050.3 | Exchange WCO Party, Address and Communication objects both ways | Gap | E14v, E14w. registration/enquiry_crosswalk.go maps selected trader fields only. |
| REG-050.A | VAT or customs suspension for non-compliance or deregistration sends a declaration hold within 60 seconds | Gap | E14y. A restricted enquiry result has no push deadline. |
| REG-050.B | Customs grants Tier 1 or 2 and registry risk reflects trusted status | Gap | E14x adds versioned inbound changes and reassessment. |

## Decisions

The [roadmap boundary](roadmap-v1.2.md#not-in-this-backlog) keeps three areas out of scope.

- **Country scope.** Additional country packs are out of scope. Use only the fictional Republic of Example.
- **Risk scoring.** Machine-learning risk scoring is out of scope. Keep deterministic rules.
- **Module boundary.** Real downstream systems are out of scope. Test registry messages with simulated consumers.

The following rules resolve the overlapping requirements.

- **Tier 2 approval (REG-021, REG-017).** A definitive automated match clears a Tier 2 change on its own. A failed or inconclusive check sends the change to an independent reviewer who needs documentary evidence to approve it. Tier 3 always requires independent approval. No contributor may approve a change at Tier 2 or above.
- **Individual lookup (REG-019, REG-045).** Individual lookups return only validity and status. Only business and VAT lookups return dated replies, applicable cessation dates and signed consultation proofs.
- **Study leave (REG-040).** Count back the configured number of days from the exact expiry date. The Republic of Example warns 30 days before expiry. Month 35 of 36 illustrates this rule and never triggers a separate warning.
- **Digital VAT clock (REG-006, REG-025).** Only active processing counts towards the 48 hours. Pause while waiting for applicant evidence or legal advice and resume once all requested material arrives. Record active time and time on hold separately.

## Summary

| Status | Behaviour rows | Acceptance cases | Total |
| --- | ---: | ---: | ---: |
| Done | 36 | 27 | 63 |
| Planned | 25 | 27 | 52 |
| Gap | 73 | 46 | 119 |
| Excluded | 2 | 0 | 2 |
| **Total** | **136** | **100** | **236** |

The 119 gap rows span 49 requirements. Each entry gives the row suffix followed by the new items that close it. The table above supplies the behaviour and evidence for each row.

| Requirement | Gap rows and follow-ups |
| --- | --- |
| REG-001 | B (E13g) |
| REG-002 | A (E14v) · B (E14v) |
| REG-003 | 3 (E13a) · A (E13a) |
| REG-004 | 1 (E13h) · 2 (E13h) · A (E13h) · B (E13i) |
| REG-005 | 3 (E7e) · A (E7e) · B (E7f) |
| REG-006 | 1 (E13j, E14z) · 2 (E13j) · A (E13j, E13k, E13f) · B (E13k, E13v) |
| REG-007 | 1 (E13a) |
| REG-008 | 1 (E11e) · A (E11e) |
| REG-009 | 2 (E13l) · 3 (E13n) · A (E13m) |
| REG-010 | 3 (E13c) · A (E13b, E13c) |
| REG-011 | 1 (E6d) |
| REG-012 | 1 (E13q) · 2 (E13q, E13r) · 3 (E13v) · A (E13u, E13v) · B (E13w) |
| REG-013 | 2 (E13x) · 3 (E13y) · A (E13x, E13z) · B (E13y) |
| REG-014 | 1 (E3f, E4f, E14t, E14u) · 2 (E1e, E14t, E14u) · A (E14u) |
| REG-015 | 2 (E14e, E14z) · 3 (E14f) · 4 (E14g, E14h) · A (E14g, E14h) · B (E14f) |
| REG-016 | B (E14z) |
| REG-017 | 2 (E13e, E14n, E3f, E4g, E14c, E15h, E15j) · 3 (E14l, E14m) · A (E14l, E14m) |
| REG-018 | 3 (E14a, E14b) · 4 (E14c) · A (E14b, E14c) · B (E14d) |
| REG-019 | 1 (E14i, E14k) · 2 (E14i, E14j) · A (E14j, E14i) · B (E14i, E14k) |
| REG-020 | 1 (E2k, E14o) · A (E14o) · B (E2l, E14p, E14q) |
| REG-021 | 2 (E2i) · 3 (E2m, E7e, E14n) · 4 (E2i, E7e, E14n) |
| REG-022 | 1 (E11f) |
| REG-023 | 2 (E13o, E15d, E15e) · 4 (E13p) · A (E13o) · B (E13p) |
| REG-024 | 1 (E13b, E13d) · 2 (E13e) · A (E13c, E13d) · B (E13e) |
| REG-025 | 2 (E13f) · B (E13f) |
| REG-026 | 2 (E6e) · B (E6e) |
| REG-027 | 1 (E13s) · 2 (E13t) · 3 (E13s) · 4 (E13u) · A (E13t) · B (E13s) |
| REG-028 | 1 (E10e, E10h) |
| REG-029 | 2 (E10g) |
| REG-030 | 1 (E10f, E13r) |
| REG-031 | 2 (E13r) |
| REG-032 | 1 (E5f) · 2 (E2h, E5f) |
| REG-033 | 2 (E14r) · A (E14r) |
| REG-034 | 1 (E13a) |
| REG-036 | 1 (E13o) · 2 (E8d) · 3 (E14a, E14b) · A (E8d, E14r) |
| REG-037 | A (E2j) |
| REG-038 | 1 (E3e) |
| REG-039 | 1 (E3f) · 4 (E3g) · 6 (E3g) · A (E3g) |
| REG-040 | 3 (E3h) |
| REG-041 | A (E3i) |
| REG-042 | 1 (E4e, E4f) |
| REG-043 | 2 (E4f, E4h, E14s) |
| REG-044 | 1 (E4f, E4g) · 3 (E4i) |
| REG-045 | 1 (E4f, E5f) · 3 (E4e, E4g) · 6 (E4g, E9f) · B (E14i, E14k) |
| REG-046 | A (E5d) |
| REG-047 | 3 (E5e) |
| REG-048 | 2 (E9f, E10g) · 3 (E9e) |
| REG-049 | 2 (E1d, E1e, E4i, E1f to E1i) · A (E4i, E1d) |
| REG-050 | 1 (E14v, E14w) · 2 (E14x) · 3 (E14v, E14w) · A (E14y) · B (E14x) |
