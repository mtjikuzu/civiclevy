# CivicLevy Taxpayer Registry PRD v1.2 (text edition)

Machine-extracted text of `prd-v1.2.pdf` in this directory, kept so agents can read and search it. Page furniture is removed and requirement ids are marked as headings; tables may read out of order, so check the PDF when a passage is unclear.

This PRD is the long-term product reference. Where it conflicts with `../../ARCHITECTURE.md` or `../registry-build-pack.md`, those win; `../roadmap-v1.2.md` records how the PRD maps onto the build.

CIVICLEVY OPEN-SOURCE TAX ADMINISTRATION PLATFORM · RELEASE 1 REFERENCE
SPECIFICATION

CivicLevy Taxpayer Registry:
Product Requirements Document
Version 1.2 (Comprehensive Reference Edition) — Country-Agnostic Core Specification, Full

Operational Lifecycle Coverage, Canonical 24-Table Data Model, Six Lifecycle State Machines,
Declarative Country Pack Architecture, and Validated International Standards Alignment.

DOCUMENT VERSION

OPEN-SOURCE LICENSE

REFERENCE ARCHITECTURE

REQUIREMENT COVERAGE

REFERENCE COHORT

NORMATIVE TARGETS

PRD v1.2 (Release 1 Series)

Apache-2.0 (DPGA-Aligned)

50 Normative Specs (REG-001 – 16 SADC Member States
REG-050)

Go · PostgreSQL 16 · OpenAPI
3.1 · CEL

IMF TADAT POA 1 "A" · OECD TA
3.0

Provenance & Abstraction Guarantee

Every requirement in this specification explicitly separates BODY STANDARD (mandated or formally
recommended by IMF TADAT, OECD, WCO, ATAF, FATF, UNSD, ISO, or W3C), COMMON PRACTICE
(proven operational patterns abstracted from live national tax administrations worldwide), and
CIVICLEVY REC (CivicLevy architectural defaults). Country-specific statutory rules are strictly
isolated in versioned Country Packs so any revenue authority worldwide can adopt the core
unmodified.

TABLE OF CONTENTS

1. Vision, Scope, Non-Goals & Core vs. Country Pack Architecture
2. Users, Roles & Segregation of Duties (SoD)
3. Guiding Principles & International Standards Provenance
4. Comprehensive Registry Requirements Catalog (REG-001 to REG-050)
5. Canonical PostgreSQL Data Model & Standards Crosswalk
6. Lifecycle State Machines & Transition Guard Matrices
7. Country Pack Configuration & 16-State SADC Reference Cohort
8. External Integrations, OpenAPI 3.1 & Notification Catalog
9. Security, Privacy, Audit & Data Protection Requirements
10. Non-Functional Requirements & Scale Envelope
11. IMF TADAT POA 1 Scoring Alignment Matrix
12. Downstream Module Handoff Contracts & Roadmap
13. Open Questions, Governance & Implementation Risks
14. Verified Primary-Source Bibliography

2
4
6
9
25
31
33
36
39
40
41
42
43
43

CivicLevy Release 1 — Taxpayer Registry PRD v1.2
1. Vision, Scope, Non-Goals & Core vs. Country Pack
Architecture

## 1.1 Vision & Strategic Whitespace

CivicLevy is an Apache-2.0 open-source tax administration platform engineered as a Digital Public

Good (DPGA Standard) that any national or sub-national revenue authority can adopt, configure for
domestic statute, and operate independently without vendor lock-in. Whereas international bodies
such as the IMF TADAT Secretariat, the OECD Forum on Tax Administration, the World Customs
Organization (WCO), and the African Tax Administration Forum (ATAF) publish mature assessment
frameworks and data standards, no production-grade, open-source reference implementation exists
that translates those standards into a deployable Go + PostgreSQL single-binary core with
declarative country configuration.
Release 1 establishes the foundational Taxpayer Registry: the authoritative system of record for
who taxpayers are, how they are uniquely identified, how they enroll and verify identity, which tax
and customs obligations apply to them, who owns or represents them, and how the register remains
continuously accurate across their full economic lifecycle.

## 1.2 Release 1 v1.2 Scope & Evolution from v1.0

Version 1.0 of this PRD established 22 foundational requirements ( REG-001 through REG-022 )
grounded in TADAT Performance Outcome Area 1 (POA 1), OECD Tax Administration 3.0, and FATF
Recommendations 24 and 25. This v1.2 Comprehensive Reference Edition preserves every v1.0
requirement verbatim in ID and scope while extending the specification to 50 normative
requirements ( REG-001 – REG-050 ), a 24-table canonical PostgreSQL data model, 6 guarded
lifecycle state machines, an OpenAPI 3.1 contract, an abstracted 12-family notification and W3C
Verifiable Credential catalog, and a 16-state SADC reference Country Pack cohort.
To ensure full operational completeness rather than purely theoretical compliance, v1.2 specifies
every real-world operational workflow required by a modern national revenue authority—including
controller-level duplicate adjudication, legal-advice holds, ex-officio compulsory registration, fieldlevel modification diffs, immutable legal-form guards, six-step suspension and deregistration
clearance pipelines, inter-office and Large Taxpayer Office (LTO) transfers, business succession
continuity, and diplomatic VAT refund certificates—delivered through API-first, event-driven,
standards-compliant digital public infrastructure.

## 1.3 Explicit Non-Goals (Release 1)

Return Filing, Assessment & Tax Calculation: Handled by Release 2 (Filing & Returns PRD v1.2);

Release 1 supplies obligation activation, FYE updates, and period truncation events via the Filing
module outbox contract.
Taxpayer Ledger, Payment Processing & Refund Disbursement: Handled by Release 3 (Taxpayer
Ledger) and Release 4 (Payments & Refunds); Release 1 queries net balance polarity (Credit/Debit/Zero) during
clearance gates and triggers refund or enforcement tasks.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Audit Execution, Objections & Debt Enforcement Actions: Handled by Release 5 (Audit & Risk)
and Release 6 (Enforcement & Relief); Release 1 checks for unclosed cases prior to suspension,
deregistration, or transfer.
Hardcoded National Tax Law: No national TIN regex, statutory turnover threshold, office
hierarchy, or tax-type matrix may ever be hardcoded in Go; all jurisdictional rules live exclusively
in versioned Country Packs.

## 1.4 Core Engine vs. Country Pack Separation Architecture

Every registry capability is cleanly partitioned across three architectural boundaries: (1) CivicLevy
Core Engine (universal tax-administration behavior compiled into the Go service), (2) Country Pack
Policy (jurisdictional thresholds, legal forms, statutory timers, and tax matrices externalized in
versioned YAML/CEL), and (3) Digital-First Modernization Defaults (replacing paper-era
bottlenecks such as physical certificate books and manual courier gates with verifiable digital
credentials and electronic dossiers).
Lifecycle
CivicLevy Core Engine
Country Pack Policy
Digital-First
Domain
(Country-Agnostic)
(YAML / CEL)
Modernization Default
Onboarding & Draft save/resume, single- TIN regex & check digit, Real-time payroll/RTI
Tax Types
issue receipt, deterministic ID-type matrix, mandatory APIs and
+ fuzzy dedup queue,
tax-type matrix, VAT
cryptographically
Controller adjudication,
effective-date rule (1st of signed W3C VC 2.0
Legal Advice hold, Ex-officio 1st/2nd month),
certificates instead of
compulsory registration
backdating ceilings.
physical registration
( REG-023 – 027 ).
booklets.
Profile
Tiered change engine
Immutable legal-form
Cryptographic
Modification (direct contact self-service pairs (e.g.,
delegated agent
vs. approval-gated master Trust/Diplomat/Gov), LTO mandates and
data), concurrent lock, field- sector auto-transfer list automated bank
level diff log, immutable
(e.g., mining/extractives), account name-match
transition guard,
certificate-reissue trigger KYC webhooks.
Commissioner escalation
fields.
( REG-028 , 032 – 037 ).
Tax-Type
Pre-suspension obligation Reminder day (default 7), Transactional
Suspension & generation, automated
auto-cancel day (default CloudEvents outbox
Reactivation reminder/auto-cancel
15), debit enforcement
and idempotent SLA
timers, 6-step clearance
trigger (default 30d), max workers replacing
case, account locking, time- dormancy/study window fragile daily batch
bound
(default 36m).
polling.
dormancy/reactivation
monitors ( REG-038 – 041 ).

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Lifecycle
CivicLevy Core Engine
Domain
(Country-Agnostic)
Taxpayer & External Civil/Business
Tax-Type
registry pre-verification,
Deregistration obligation truncation

( period_to = effective
date) + intervening return
(+10d), unclosed
case/return/balance gates
( REG-042 – 045 ).
Inter-Office & Jurisdiction/LTO transfer
Segment
request, address
Transfer
verification, unclosedcase/return clearance,
account lock
( PENDING_TRANSFER ),
digital dossier handover &
receiving-office activation
( REG-046 – 047 ).

Country Pack Policy
(YAML / CEL)

Digital-First
Modernization Default

Office/district catchment
polygons, LTO/MTO/STO
turnover & sector routing
rules, optional physicalarchive tracking flag for
paper transitions.

Instant electronic
dossier and DMS
attachment handoff
with non-blocking
archive barcode
support.

Intervening return duedate offset (default +10d),
write-off tolerance for
trivial balances,
mandatory external
registry checks per legal
form.

Unified cross-module
Task Propagation
Notices (TPNs) and
instant W3C Bitstring
Status List revocation
( REG-048 – 049 ).

2. Users, Roles & Segregation of Duties (SoD)

CivicLevy separates external ecosystem participants from internal revenue administration roles and
enforces strict Role-Based and Attribute-Based Access Control (RBAC + ABAC) scoped by office,
taxpayer segment (e.g., LTO/MTO/STO), and statutory authority tier. Internal roles directly
incorporate the proven segregation-of-duties boundaries observed across live national tax
administrations while remaining configurable per Country Pack.

## 2.1 External Ecosystem Actors
Actor Category

Primary Registry Interactions

Natural Persons

Authentication & Mandate
Controls

Self-registration, TIN certificate
download, direct contact updates, taxtype enrollment,
suspension/deregistration requests,
agent mandate grants.
Entity & branch onboarding,
UBO/shareholder/trustee declarations,
bank account verification, FYE & ISIC
updates, succession/takeover filing.

National Digital ID (OIDC / MOSIP
eSignet / eIDAS 2.0 Wallet), MFA
OTP, or Assisted Officer counter
capture.

(Resident & NonResident)

Legal Entities,
Trusts &
Partnerships

Authenticated via verified Public
Officer, Director, Trustee, or
Managing Partner linked to an
active individual identity.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Actor Category

Primary Registry Interactions

Non-Resident
Simplified remote VAT/GST registration
Digital Suppliers & without local permanent establishment,
Marketplaces
currency/bank updates, simplified
Diplomats &
Exempt Bodies
Tax Practitioners,
Public &
Accounting
Officers
Customs & Trade
Brokers / InterAgency Systems

Authentication & Mandate
Controls

Dedicated remote-supplier
onboarding portal with corporate
email/domain verification,
deregistration.
LEI/home-registry check, and MFA.
Accredited mission/diplomat registration, Ministry of Foreign Affairs /
diplomatic VAT refund certificate
Protocol attestation feed or
issuance and renewal, mission-staff
verified diplomatic accreditation
lifecycle updates.
credential.
Act on behalf of taxpayers under scoped, Verified professional practice
time-bound mandates; submit
registration number + explicit
applications, modifications, and
taxpayer-signed digital mandate
supporting evidence.
(bank-edit restricted for in-person
walk-in agents per REG-036 ).
Query public TIN/VAT validity (VIES
mTLS + OAuth2 client credentials
pattern), verify W3C VC 2.0 QR
for G2G feeds; rate-limited
certificates, consume trader/AEO status anonymous/API-key access for
via machine-to-machine APIs.
public TIN validity lookup.

## 2.2 Internal Revenue Administration Roles & Segregation of Duties

To prevent insider fraud, ghost-taxpayer creation, and unauthorized write-offs or premature
deregistrations, CivicLevy enforces non-overlapping workflow duties across six core operational
roles plus system governance roles:
Internal Role
Permitted Registry Operations
Mandatory Segregation of Duties
(SoD) Guard
Registration
Capture assisted registrations, save drafts, Cannot approve own captured
Officer
print single-issue receipt, capture
registrations, master-data edits, or
(Maker /
modifications, initiate
lifecycle transitions (enforced fourFrontline)
suspension/deregistration/transfer
eyes maker-checker).
requests, complete approved notifications.
Registration
Approve, reject, or send back registration Cannot approve requests they
Supervisor
applications, tax-type additions, master- personally captured or edited;
(Checker /
data diffs, and clearance case initiations; scoped to assigned office/region
Approver)
escalate complex cases to Legal Officer or or segment (LTO/MTO/STO).
Commissioner.
Deduplication
Inspect applications held in
Isolated from frontline capture to
Controller
DUPLICATE_HOLD with highlighted fieldprevent collusion in creating
(Identity
duplicate TINs for VAT refund
level matches; adjudicate as Not
Adjudicator)
fraud or threshold splitting.
Duplicate , Confirmed Duplicate
(reject/merge), or Send Back .

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Internal Role

Permitted Registry Operations

Legal Advisory
Officer

Receive applications or modifications
placed on LEGAL_ADVICE_HOLD ; record
binding statutory interpretation and upload
legal opinion before returning to
Supervisor.
Execute multi-step Suspension,
Deregistration, and Inter-Office Transfer
clearance cases; monitor
return/case/balance gates, dispatch TPN
tasks, lock accounts, and submit for final
approval.
Adjudicate statutory exceptions defined in
Country Pack (e.g., 12-period
annual/monthly VAT frequency changes,
ex-officio force-registration overrides,
high-value write-off waivers).
Admin manages Country Pack
deployments, RBAC policies, and
integration keys; Auditor holds read-only
access to bitemporal history, field diffs,
and hash-chained audit logs.

Lifecycle Case
Officer

Commissioner /
Statutory
Approver
System Admin &
External Auditor

Mandatory Segregation of Duties
(SoD) Guard
Read-only on taxpayer master
tables; advisory decision is
cryptographically logged and
immutable once attached.

Cannot unilaterally finalize
deregistration or transfer without
Supervisor sign-off and automated
zero-blocker gate pass (unless
statutory override logged).
Multi-factor step-up authentication
required; every decision produces
an immutable executive audit
record.
System Admin has zero permission
to alter taxpayer master records or
bypass audit logging; Auditor has
zero write privileges.

3. Guiding Principles & International Standards Provenance

CivicLevy's architecture is governed by twelve normative principles. In accordance with strict
provenance hygiene, every principle and downstream requirement explicitly distinguishes between:
(a) BODY STANDARD (requirements or formal standards published by recognized international
bodies), (b) COMMON PRACTICE (proven operational patterns across revenue administrations,
proven across modern national tax administrations), and (c) CIVICLEVY REC (opinionated
engineering defaults designed for open-source maintainability, security, and scalability).
Guiding
Strength
Primary
Concrete Architectural
Principle
International
Consequence in CivicLevy
Source
1. Register
BODY STANDARD
IMF TADAT POA 1 Built-in deduplication, automated
Integrity as
(P1-1, P1-2)
dormancy transitions, third-party
Primary KPI
registry cross-checks, and native
TADAT hygiene dashboards.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Guiding
Principle

Strength

2. Tax
Administration
3.0 & OnceOnly

BODY STANDARD

3. Meaningless, BODY STANDARD
Lifetime-Unique
TIN
4. Unified Tax– BODY STANDARD
Customs Trader
Identity
5. Beneficial
Ownership
Transparency

BODY STANDARD

6. Simplified
DigitalEconomy VAT

BODY STANDARD

7. Standardized
Economic &
Entity Coding

BODY STANDARD

8. Open Digital
Identity &
Verifiable
Credentials

BODY STANDARD

Primary
International
Source

Concrete Architectural
Consequence in CivicLevy

OECD TA 3.0
(2020); OECD
ISORA 2025

Registration embedded in natural
systems (company incorporation,
payroll, e-commerce) via OpenAPI
3.1; never re-ask for data held by
Civil or Business Registries.
IMF TADAT; OECD Master TIN carries zero mutable
AEOI TIN Portal
semantics (no district, gender, or
legal-form bits), includes a
mathematical check digit, and is
never reused after death or
dissolution.
WCO Data Model & Single master TIN shared with
EORI; WCO DM /
Customs (ASYCUDA World / Single
Single Window
Window) by default, with optional
1:1 EORI/Trader-ID alias and
synchronized AEO status.
FATF R.24 (2023) & First-class entity–person–
R.25 (2024); Open relationship graph capturing
Ownership BODS direct/indirect ownership, control
v0.4
chains, trust
settlors/trustees/beneficiaries, and
PEP flags.
OECD/ATAF VAT
Lightweight, remote-only
Digital Toolkit;
registration track for non-resident
UNCTAD Digital
B2C digital suppliers and deemedTrade (2024)
supplier marketplaces without
requiring a local fiscal
representative by default.
UNSD ISIC Rev. 5 Native support for ISIC Rev. 5 (with
(2024/2026); ISO Rev. 4 crosswalk), ISO 3166
17442 LEI / GLEIF country/subdivision codes, ISO
4217 currencies, ISO 20275 ELF
legal forms, and 20-char ISO 17442
LEI.
MOSIP; W3C VC
Pluggable OIDC/eSignet identity
Data Model v2.0
binding and cryptographically
(2025); eIDAS 2.0 / signed W3C VC 2.0 registration
EUDI
certificates with offline QR
verification and Bitstring Status List
revocation.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Guiding
Principle

Strength

Primary
International
Source

9. Dynamic
Risk-Based
Segmentation

BODY STANDARD

10. PreClearance
Lifecycle
Hygiene

COMMON PRACTICE International Tax

11. Strict Core /
Country Pack
Separation

CIVICLEVY REC

DPGA Standard;
Open-Source DPI
Lessons (MOSIP,
DHIS2)

12. Bitemporal
Audit & EventDriven Outbox

CIVICLEVY REC

IMF Digitalization
(2026); CivicLevy
Architecture

IMF LTO
Segmentation
(2022); ATAF
African Tax Outlook
Administration
Operational
Practice

Concrete Architectural
Consequence in CivicLevy
Automated
LTO/MTO/STO/Micro/HNWI
classification driven by Country
Pack turnover, asset, and strategicsector rules (e.g., extractives,
telecoms, financial institutions).
No tax type or taxpayer can
suspend, deregister, or transfer
without passing automated return,
open-case, and balance clearance
gates with locked intermediate
states.
Single compiled Go binary +
versioned Git-managed Country
Packs (YAML + sandboxed CEL
expressions) ensure upgrades
never break domestic statutory
rules.
Every attribute tracks both validtime (effective date) and
transaction-time (audit timestamp),
emitting atomic CloudEvents via a
PostgreSQL transactional outbox.

ACCESS CHANNELS

CIVICLEVY REGISTRY CORE (Go + PostgreSQL 16)

INTER-AGENCY & MODULES

Self-Service Portal

OpenAPI 3.1 Gateway · OIDC / eSignet / eIDAS 2.0 · RBAC/ABAC

Civil & Business Reg.

Assisted Field Kit

Identity & Deduplication

Web / Mobile / USSD

Offline-First Officer UI

Natural Systems API
ERP / Payroll / Agents

Public Lookup API

Lifecycle & Clearance

TIN Engine · Fuzzy Match
Controller Adjudication

Modify · Suspend · Dereg
Transfer · Legal Hold

UBO & Entity Graph

Obligations & Credentials

FATF R.24/25 · BODS v0.4
LEI · Succession · Groups

MOSIP · Company · BO

Customs & Single Win.

WCO DM · ASYCUDA · AEO

Filing & Accounting

Tax-Type FIN · Segments
W3C VC 2.0 Certificates

Filing · Ledger · Refunds

Case, Audit & Debt

VIES / QR VC Verifier

TIN Format · Tax Matrices · LTO Thresholds · Statutory Timers · i18n

Country Pack Engine (Versioned YAML + CEL Rules)

CAM · TPN Tasks · Risk

Non-Resident Digital VAT

Bitemporal PostgreSQL Store · Hash-Chained Audit · CloudEvents Outbox

Banks · CRS/AEOI · Stats

Figure 1: CivicLevy Release 1 Taxpayer Registry Ecosystem Architecture — isolating country-specific policy in
the declarative Country Pack while exposing standardized APIs and CloudEvents to internal modules and
national digital public infrastructure.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2
4. Comprehensive Registry Requirements Catalog (REG-001
to REG-050)

This catalog unifies the 22 foundational requirements from PRD v1.0 ( REG-001 – REG-022 ) with 28
operational and standards-driven extensions ( REG-023 – REG-050 ) derived from international taxadministration standards and proven operational practice. Every requirement specifies MoSCoW
priority, normative provenance, configurability boundary, primary source, and testable
Given/When/Then acceptance criteria.

## 4.1 Identity, TIN Design & Taxpayer Taxonomy (REG-001 to REG-008)

### REG-001

Meaningless, Checksummed, Lifetime-Unique TIN MUST BODY STANDARD

Country Pack

Normative Source & Goal: IMF TADAT POA 1 (P1-1); OECD AEOI TIN Portal; ATAF ATO
Generate one globally unique Taxpayer Identification Number (TIN) per taxpayer embedding no
mutable semantic meaning (no office, region, gender, or legal-form bits), protected by a
configurable mathematical check digit (e.g., ISO 7064 Mod 97-10, Damm, or Luhn), and permanently
non-reusable even after death, dissolution, or deregistration.
Given a newly approved taxpayer application, When the TIN engine allocates an identifier, Then it
matches the Country Pack length/format regex, passes check-digit validation, and contains zero
mutable demographic or office codes.
Given a deregistered or deceased taxpayer TIN, When any future registration or import attempts to
allocate or reassign that TIN, Then the core rejects the operation with ERR_TIN_REUSE_FORBIDDEN .

### REG-002

Single TIN Across Taxes & Customs MUST BODY STANDARD Country Pack

### REG-003

Comprehensive Taxpayer Entity Taxonomy MUST BODY STANDARD Country Pack

Normative Source & Goal: WCO Data Model / EORI Guidance; IMF TADAT P1-1; UNCTAD ASYCUDA
Use one master TIN across all domestic tax types and customs declarations by default, while
supporting an optional 1:1 linked external Trader ID / EORI / Importer-Exporter Code in
taxpayer_identifiers for jurisdictions operating separate domestic customs registries.
Given a business approved for Income Tax and Importer/Exporter status, When the registration
completes, Then one master TIN is issued and synchronized to Customs as the primary Trader ID.
Given a Country Pack configured with separate domestic customs codes, When a customs code is
linked, Then the registry enforces a strict 1:1 active mapping and exposes both via the WCO Party API.
Normative Source & Goal: IMF TADAT P1-1; ISO 20275 ELF; National Revenue Entity Standards
Support all canonical taxpayer classes: Natural Persons (resident, non-resident, sole proprietor),
Legal Persons (private/public companies, close corporations, cooperatives, state-owned
enterprises), Partnerships, Trusts & Estates, Government/Public Bodies, Non-Profit/Exempt
Organizations, Diplomats/International Organizations, and VAT/Corporate Groups, mapped to ISO
20275 Entity Legal Form (ELF) codes.
Given any entity type configured in the Country Pack taxonomy, When an application is opened, Then
the dynamic schema enforces only the subtype-specific mandatory attributes (e.g.,

CivicLevy Release 1 — Taxpayer Registry PRD v1.2
Trustee/Beneficiary for Trusts, Incorporation No. & FYE for Companies).
Given a taxpayer registered as a sole proprietor, When the individual acquires additional business
trade names, Then all trade names attach under the single individual TIN without creating duplicate
TINs.

### REG-004

National Digital ID & Civil Registry Linkage MUST BODY STANDARD Country Pack

Normative Source & Goal: OECD TA 3.0; MOSIP Architecture; eIDAS 2.0 / EUDI; IMF Digitalization (2026)
Bind individual taxpayers to authoritative national foundational ID systems (e.g., MOSIP via
OIDC/eSignet, Civil Registry API, or eIDAS 2.0 Wallet) using tokenized/hashed reference links where
legally required, auto-populating verified demographic fields (legal name, DOB, gender, citizenship,
vital status) under the Once-Only principle.
Given a resident authenticating via MOSIP eSignet or national eID, When they initiate registration,
Then verified demographic attributes pre-fill as read-only fields and skip manual identity-document
review.
Given an authoritative Civil Registry death notification feed, When a matched individual is marked
deceased, Then the registry flags the taxpayer for estate/deregistration processing and halts
automated non-filer penalties.

### REG-005

Beneficial Ownership & Related-Party Graph (FATF R.24/25 & BODS v0.4) MUST

BODY STANDARD Country Pack

Normative Source & Goal: FATF R.24 (Mar 2023) & R.25 (Mar 2024); Open Ownership BODS v0.4 (Jun
2024)

Maintain a versioned, multi-hop ownership and control graph capturing Ultimate Beneficial Owners
(UBOs) above configurable ownership/voting thresholds (default ≥ 25% or effective control),
directors, partners, shareholders (with profit/equity share %), trust
settlors/trustees/protectors/beneficiaries, Politically Exposed Person (PEP) flags, and corporate
parent/subsidiary hierarchies, exportable natively in BODS v0.4 JSON.
Given a legal entity or trust application, When ownership percentages are captured, Then the system
validates sum-of-direct-shares ≤ 100%, flags every natural person meeting the Country Pack UBO
threshold, and records BODS v0.4 Entity/Person/Relationship statements.
Given a multi-layer holding structure, When an authorized officer or FIU queries the UBO graph, Then
the system traverses indirect ownership chains and computes effective beneficial ownership
percentages.

### REG-006

Simplified Non-Resident Digital Supplier & Marketplace Registration MUST

BODY STANDARD Country Pack

Normative Source & Goal: OECD/ATAF VAT Digital Toolkit for Africa; UNCTAD Digital Trade (2024)
Provide a streamlined, online-only simplified VAT/GST registration track for non-resident suppliers of
cross-border B2C digital/remote services and deemed-supplier electronic marketplaces, eliminating
local physical-address, local bank-account, and local fiscal-representative mandates unless
overridden by Country Pack.
Given a non-resident SaaS or marketplace operator registering under the simplified digital VAT track,
When they submit corporate registration details, LEI/home TIN, and foreign settlement bank details,

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Then the system issues a Digital-VAT-scoped TIN within the Country Pack SLA (default ≤ 48h) without
requiring a domestic address.
Given a non-resident supplier registered solely under simplified VAT, When tax obligations are
evaluated, Then the system restricts obligations to simplified VAT returns and suppresses domestic
CIT/PAYE triggers.

### REG-007

Diplomats, Diplomatic Missions & Exempt Bodies SHOULD COMMON PRACTICE

Country Pack

Normative Source & Goal: Vienna Convention Tax Immunities; International Diplomatic Tax Practice
Support specialized profiles for foreign embassies, accredited diplomats, Public International
Organizations (PIOs), and statutory charities/exempt bodies, storing accreditation numbers,
diplomatic immunity validity windows, and exemption-scope codes.
Given an accredited diplomat or mission application with valid Foreign Affairs accreditation, When
approved, Then the profile records immunity start/end dates and suppresses standard income-tax

filing obligations.
Given an accreditation expiry date is reached without renewal, When the daily scheduler runs, Then
exemption flags suspend automatically and an officer review task is raised.

### REG-008

EOI, CRS, Pillar Two & Global Entity Metadata SHOULD BODY STANDARD Fixed Core

Normative Source & Goal: OECD CRS / AEOI; OECD Global Forum; ISO 17442 LEI / GLEIF
Store tax residency jurisdictions (ISO 3166-1 alpha-2), foreign TINs, CRS entity classifications
(Financial Institution, Active/Passive NFE), Multinational Enterprise (MNE) ultimate-parent links for
GloBE/Pillar Two readiness, and 20-character ISO 17442 Legal Entity Identifiers (LEI) verified against
GLEIF check digits (ISO 7064 Mod 97-10).
Given a corporate taxpayer providing an LEI, When saved, Then the core validates the 20-character
ISO 17442 structure and Mod 97-10 checksum and optionally refreshes Level 1/2 parent metadata via
GLEIF API.
Given a taxpayer with multiple tax residencies, When an AEOI/CRS extract is generated, Then all
active foreign TINs and ISO 3166-1 residency codes export cleanly without loss.

## 4.2 Onboarding, Deduplication & Third-Party Validation (REG-009–011, REG-023–
026)

### REG-009

Pluggable Third-Party Verification at Onboarding MUST BODY STANDARD

Country Pack

Normative Source & Goal: IMF TADAT P1-1; IMF Digitalization (2026); OECD TA 3.0 Once-Only
Support synchronous and asynchronous verification adapters against Civil Registries,
Company/Business Registries, Beneficial Ownership Registers, Bank Account KYC/Name-Match
APIs, and Telecom/Utility registries, with graceful fallback to officer documentary review when
external agencies are offline.
Given an active Business Registry adapter, When a company enters its incorporation number, Then
legal name, incorporation date, status, and directors are fetched and verified within 3 seconds (or
queued asynchronously on timeout).

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Given an external registry outage, When an application is submitted, Then onboarding is not blocked;
the verification status is recorded as PENDING_EXTERNAL_VERIFY for automated retry or manual
override.

### REG-010

Deterministic & Fuzzy Duplicate Detection Engine MUST BODY STANDARD

Country Pack

Normative Source & Goal: IMF TADAT P1-1 (Clean of Duplicates); Identity Resolution Best Practice
Execute real-time deterministic key checks (National ID, Passport + Issuing Country, Company
Registration No., Bank Account, LEI) and configurable fuzzy/phonetic matching (Individual Name +
DOB + Gender; Business Legal/Trade Name + Registration/Trade No. using JaroWinkler/Soundex/trigram similarity) prior to TIN issuance.
Given a new application matching an existing active or dormant taxpayer on any deterministic key or
exceeding the Country Pack fuzzy score threshold, When submitted, Then TIN issuance is blocked

and the application routes automatically to DUPLICATE_HOLD .
Given a fuzzy match below the block threshold but above the advisory threshold, When reviewed by a
Supervisor, Then candidate matches display side-by-side with field-level similarity scores.

### REG-011

Bulk Register Cleansing & Non-Registrant Discovery MUST BODY STANDARD

Country Pack

Normative Source & Goal: IMF TADAT P1-2 (Knowledge of Potential Taxpayer Base); ATAF Informal Sector
Provide batch ingestion and record-linkage pipelines to cross-match the active register against
third-party datasets (Customs importers, Company Registrar, Public Procurement vendors, Mobile
Money/Payment gateways, Digital Platforms/DPI-MCAA, Land & Vehicle registries) to identify
unregistered economic operators and quarantine stale historical records.
Given a third-party vendor or customs importer batch file, When ingested into the Discovery Pipeline,
Then unmatched entities above Country Pack materiality thresholds generate prioritized registration
leads.

Given migrated records from prior systems failing mandatory identity validation, When cleansing runs,
Then unverified records are quarantined as DORMANT / UNVERIFIED without corrupting active filing
denominators.

### REG-023

Fixed Core

Draft Capture, Save-Resume & Single-Issue Receipt MUST COMMON PRACTICE

Normative Source & Goal: Assisted Counter & Low-Bandwidth Service Operations
Allow both self-service taxpayers and frontline Registration Officers to save incomplete applications
in DRAFT_CAPTURE state, resume across sessions, attach scanned/digital evidence with SHA-256
checksums, cancel unsubmitted drafts, and issue a tamper-evident Acknowledgement Receipt
strictly once upon submission (subsequent copies watermarked DUPLICATE COPY ).
Given an officer capturing a multi-page business application, When they click Save Draft, Then partial

data persists with a unique Application Reference Number and resumes without data loss.
Given a submitted application whose original receipt has already been printed/issued, When a re-print
is requested, Then the system logs the reprint event and watermarks the output as a duplicate copy.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

### REG-024

Controller Deduplication Adjudication Queue MUST COMMON PRACTICE Fixed Core

Normative Source & Goal: IMF TADAT P1-1 Segregation of Duties; Identity Adjudication Practice
Route every application in DUPLICATE_HOLD to an independent Deduplication Controller queue
displaying the candidate record alongside all matched existing taxpayers with exact conflicting
fields visually highlighted, supporting three auditable dispositions: NOT_DUPLICATE (release to
approval), CONFIRMED_DUPLICATE (reject or merge), or SEND_BACK (request documentary
clarification).
Given an application flagged by REG-010 , When opened by a Deduplication Controller, Then

matching identifiers, names, DOBs, and trade numbers are highlighted in diff view.
Given the Controller marks the case NOT_DUPLICATE with mandatory justification, When saved,
Then the application advances to Supervisor Approval with the Controller's signed clearance attached.

### REG-025

Legal Advice Hold & Statutory Escalation SHOULD COMMON PRACTICE Fixed Core

Normative Source & Goal: Administrative Law Procedural Fairness; Statutory Governance
Enable Registration Supervisors to pause complex applications (e.g., contested residency, trust
structures, diplomatic immunity, or disputed entity status) into LEGAL_ADVICE_HOLD , routing the
dossier to a Legal Advisory Officer whose formal written opinion and supporting attachments bind
the approval record before processing resumes.
Given a Supervisor escalates a pending application for legal advice with specific statutory questions,
When routed, Then the application SLA clock pauses (tracked separately as Legal Hold time) and
appears in the Legal Officer queue.
Given the Legal Officer submits an opinion, When returned, Then the Supervisor is notified and the
immutable legal opinion links permanently to the taxpayer audit dossier.

### REG-026

Ex-Officio / Compulsory (Force) Registration MUST BODY STANDARD Country Pack

Normative Source & Goal: IMF TADAT P1-2; Statutory Compulsory Registration Practice
Empower authorized revenue officers to initiate compulsory (ex-officio) taxpayer or tax-type
registration without taxpayer consent when audit, customs, or third-party discovery proves
statutory liability, recording submission_source = TAX_AUTHORITY , evidentiary basis, retroactive
effective date, mandatory Supervisor approval, and formal statutory notice delivery.
Given an unregistered business identified via customs imports or audit exceeding the VAT threshold,
When an officer initiates Force Registration with supporting evidence, Then Supervisor approval
issues a TIN/tax-type account with retroactive effective date and dispatches a formal Notice of
Compulsory Registration.
Given an ex-officio registration, When obligations activate, Then the Filing module generates backperiod returns strictly from the statutory effective date.

## 4.3 Tax-Type Obligations, Sub-Accounts & Specialized Regimes (REG-012–013,
REG-027–031)

### REG-012

Tax-Type Obligation Management & Threshold Engine MUST BODY STANDARD

Country Pack

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Normative Source & Goal: IMF TADAT P1-1; ATAF VAT Threshold Guidance; Multi-Tax Obligation
Administration

Manage enrollment, modification, and termination across Country Pack-defined tax types (CIT, PIT,
VAT/GST, PAYE/Withholding, Excise, Presumptive/Turnover Tax, Environmental/Carbon, Customs),
supporting optional tax-type sub-account numbers (FINs), mandatory auto-enrollment matrices per
entity type, voluntary vs. compulsory VAT thresholds, and provisional tax flags.
Given a newly approved corporate taxpayer, When approval commits, Then all Country Pack
mandatory tax types for that entity class auto-activate with calculated filing frequencies and emit
tax_type.activated events to Filing.
Given a taxpayer applying for voluntary VAT registration below the compulsory threshold, When
evaluated against Country Pack CEL rules, Then the system enforces voluntary-threshold
documentary requirements before Supervisor approval.

### REG-013

Dynamic Taxpayer Segmentation (LTO / MTO / STO / Micro / HNWI) MUST

BODY STANDARD Country Pack

Normative Source & Goal: IMF LTO Segmentation (2022); ATAF African Tax Outlook; IMF TADAT
Automatically classify taxpayers into configurable administrative segments (Large/LTO,
Medium/MTO, Small/STO, Micro/Informal, High-Net-Worth Individual/HNWI) using Country Pack CEL
rules combining annual turnover, total assets, tax paid, employee headcount, and strategic ISIC
sectors (e.g., mining, oil & gas, banking, telecoms), with annual scheduled re-evaluation and coolingoff hysteresis to prevent segment oscillation.
Given a taxpayer whose declared or assessed turnover crosses the Country Pack LTO threshold or
whose ISIC code enters a strategic sector, When segmentation evaluates, Then the taxpayer is
flagged for LTO reassignment with a governed transfer workflow.
Given a taxpayer hovering near a segment boundary, When annual re-segmentation runs, Then
configurable hysteresis (e.g., 2 consecutive years below threshold) prevents disruptive yearly office
transfers.

### REG-027

Tax-Type Effective-Date, Backdating & Filing-Period Rules MUST

COMMON PRACTICE Country Pack

Normative Source & Goal: Statutory Tax Commencement & VAT Effective-Date Law
Enforce Country Pack rules governing tax-type effective dates: business commencement date vs.
approval date for income tax, 1st day of the 1st or 2nd calendar month post-approval for VAT/GST,
statutory backdating ceilings (with Supervisor/Commissioner override for retroactive assessments),
and filing-period cadence (monthly, bi-monthly, quarterly, semi-annual, annual, or nonregular/occasional).
Given a VAT application approved mid-month, When the Country Pack specifies '1st of next month',
Then the VAT effective date defaults to the 1st of the following calendar month and rejects
unauthorized earlier dates unless flagged as Force Registration.
Given a business with a historical commencement date within the Country Pack backdating limit,
When CIT activates, Then obligations generate cleanly from the commencement fiscal year.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

### REG-028

Exceptional Filing-Frequency Escalation (Commissioner-Tier) SHOULD

COMMON PRACTICE Country Pack

Normative Source & Goal: Statutory Filing-Frequency Exception Governance
Route requests for statutory exceptions to standard filing cadences (such as transitioning a VAT
taxpayer to monthly/12-period filing for accelerated exporter refunds or seasonal non-regular filing)
to a designated Commissioner / Statutory Approver queue when triggered by Country Pack CEL
guards.
Given a VAT taxpayer requesting a filing-frequency change flagged as Commissioner-gated in the
Country Pack, When Supervisor recommends approval, Then the request transitions to
rather than applying immediately.
Given the Commissioner approves the exception with an effective start period, When committed,
Then the Filing module updates future return schedules cleanly from the next unopened period.
COMMISSIONER_ESCALATION

### REG-029

Diplomatic & PIO VAT Refund Certificate Management SHOULD COMMON PRACTICE

Country Pack

Normative Source & Goal: Vienna Convention on Diplomatic Relations; Indirect Tax Exemptions
Issue, track, renew, and revoke specialized Diplomatic and Public International Organization (PIO)
VAT Refund Certificates linked to exempt taxpayer profiles, recording certificate serial numbers,
validity dates, authorized diplomatic signatories, and quarterly/annual refund ceiling metadata where
applicable.
Given an accredited embassy or diplomat requesting a VAT Refund Certificate, When approved, Then
the registry issues a verifiable certificate with explicit start/expiry dates and exposes its active status
to the Refunds module.
Given a diplomat's tour of duty ends, When accreditation is revoked, Then the refund certificate
immediately transitions to REVOKED .

### REG-030

Fixed Core

Business Succession, Takeover & Continuity Tracking MUST COMMON PRACTICE

Normative Source & Goal: Going-Concern VAT Continuity & Anti-Phoenixing Controls
Capture structured business-succession and going-concern takeover records linking a successor
taxpayer to a predecessor entity—storing predecessor TIN, predecessor legal/trade name,
predecessor tax-type sub-account (FIN), transfer/purchase date, transaction value, and succession
type (Acquisition, Merger, Demerger, Incorporation of Sole Proprietor, Inheritance)—to support VAT
going-concern zero-rating and anti-phoenixing risk detection.
Given an applicant declaring they acquired an existing business as a going concern, When captured,
Then the registry validates the predecessor TIN, links both entities in business_successions , and
alerts Compliance if the predecessor holds unpaid tax debt.
Given a corporate merger, When finalized, Then the absorbed entity transitions to MERGED with a
permanent immutable pointer to the surviving successor TIN.

### REG-031

Multi-Branch, Multi-Trade-Name & Parent-Subsidiary Hierarchy MUST

COMMON PRACTICE Fixed Core

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Normative Source & Goal: OECD Pillar Two / VAT Group & Multi-Establishment Practice
Allow a single legal entity TIN to register unlimited physical/operating branches (each with distinct
geolocation, district, local contact, and optional branch payroll/VAT sub-account), multiple DBA
trade names, domestic or foreign Head Office / Parent TIN + Country links, and formal VAT Group
memberships.
Given a retail chain operating 25 regional outlets under one legal entity, When branches are
registered, Then all 25 branches link to the single master TIN without duplicating corporate

registrations while preserving per-branch address and activity data.
Given a subsidiary of a foreign MNE, When parent metadata is captured, Then parent TIN, ISO 3166-1
country, and LEI link cleanly for transfer-pricing and Pillar Two reporting.

## 4.4 Profile Modification & Master-Data Governance (REG-020–021, REG-032–
037)

### REG-020

Fixed Core

Immutable Bitemporal Effective-Dated History & Audit Trail MUST BODY STANDARD

Normative Source & Goal: IMF TADAT P1-1; Auditability & Retroactive Assessment Integrity
Maintain full bitemporal history ( valid_from / valid_to effective time + recorded_at transaction
time) for all taxpayer attributes, tax-type registrations, addresses, bank accounts, and UBOs,
enabling point-in-time historical reconstruction for any past tax year or audit dispute.
Given a taxpayer who changed legal name, address, and FYE twice over five years, When an auditor
queries the taxpayer 'as of' 2024-06-30, Then the API returns the exact historical state active on that
date.

Given any state mutation, When persisted, Then a hash-chained audit record captures actor ID, role,
channel, IP/device fingerprint, timestamp, reason code, and before/after values.

### REG-021

Tiered Profile-Change Verification & Takeover Protection MUST COMMON PRACTICE

Country Pack

Normative Source & Goal: Account-Takeover & Refund-Fraud Risk Tiering
Classify profile modifications into Country Pack-configurable risk tiers: Tier 1 Low-Risk (phone,
email, postal/correspondence preferences—direct self-service update with instant out-of-band
confirmation, no supervisor queue), Tier 2 Medium-Risk (physical address, ISIC activity, branches,
directors—automated registry check or Supervisor approval), and Tier 3 High-Risk (bank accounts,
legal name, FYE, UBOs, tax-type changes—mandatory MFA step-up, documentary evidence, and
four-eyes Supervisor approval).
Given a taxpayer updating their mobile number or email (Tier 1), When OTP-verified, Then the change

commits immediately without Supervisor queueing and sends an alert to both the old and new contact
channels.
Given a bank account modification (Tier 3), When submitted, Then the change enters Supervisor
approval, triggers bank name-match verification if configured, and flags any pending refund payouts
for hold until verified.

### REG-032

Concurrent Maintenance Request Locking MUST COMMON PRACTICE Fixed Core

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Normative Source & Goal: Transactional Concurrency & Master-Data Integrity
Prevent conflicting parallel modifications by enforcing an exclusive lock per taxpayer (or per tax-type
sub-account for independent tax-type edits) whenever an approval-gated maintenance, suspension,
deregistration, or transfer request is open, while still permitting Tier 1 emergency contact updates if
allowed by Country Pack.
Given an open pending master-data modification request for Taxpayer X, When a second officer or
portal session attempts to submit another master-data edit for Taxpayer X, Then the API rejects the
request with HTTP 409 Conflict referencing the active request ID.
Given the active request is approved, rejected, or withdrawn, When finalized, Then the concurrency
lock releases atomically in the same database transaction.

### REG-033

Fixed Core

Field-Level Diff Capture & Supervisor Highlighting MUST COMMON PRACTICE

Normative Source & Goal: Maker-Checker Diff Review & Auditability
Persist every proposed attribute change in a dedicated maintenance_field_diffs structure
storing entity_table , field_path , old_value , and new_value , so Supervisors review only the
exact delta highlighted side-by-side rather than re-reading an entire taxpayer dossier.
Given a modification request changing 3 fields out of 60 on a corporate profile, When opened by a
Supervisor, Then the UI and API present a focused 3-row before/after diff table alongside supporting
attachments.
Given approval commits, When audited, Then the immutable diff table links directly to the resulting
bitemporal entity version.

### REG-034

Immutable Legal-Form Transition Guards & Obsolete Tax-Type Pre-Deregistration

MUST COMMON PRACTICE Country Pack

Normative Source & Goal: Corporate Law & Legal Personality Integrity
Enforce a Country Pack matrix of prohibited legal-form transitions (e.g., a Trust, Diplomat, Diplomatic
Mission, PIO, or Government body cannot mutate into a Private Company or Natural Person—
requiring deregistration and fresh registration), and block any permitted taxpayer-type change while
obsolete tax types remain active.
Given an officer attempting to change a Trust's legal form to a Private Company, When validated
against the Country Pack immutability matrix, Then the system blocks the edit with
.
Given a permitted classification change where an existing tax type is no longer valid for the target
type, When submitted, Then the system rejects the change until the obsolete tax type is formally
deregistered.
ERR_IMMUTABLE_LEGAL_FORM_TRANSITION

### REG-035

Identity-Document Change Guardrails MUST COMMON PRACTICE Country Pack

Normative Source & Goal: Identity Theft Prevention & Civil Status Governance
Lock verified primary Identity Type and Identity Number fields against arbitrary editing once a
taxpayer is ACTIVE ; permit changes strictly when triggered by an authenticated statutory event

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

(e.g., naturalization/citizenship change, official Civil Registry DOB correction, or passport renewal)
accompanied by mandatory evidence and re-execution of the Deduplication Engine ( REG-010 ).
Given an active individual whose National ID was verified, When a modification attempts to alter the ID
Number without a linked Citizenship or Civil-Registry correction reason code, Then the edit is rejected.
Given a valid citizenship transition from foreign passport to national ID, When submitted, Then the
new ID runs through duplicate detection and the superseded passport remains archived in historical
identifiers.

### REG-036

Representative-in-Person Restrictions & Shared Bank Account Verification MUST

COMMON PRACTICE Country Pack

Normative Source & Goal: Refund-Diversion & Representative Mandate Controls
Enforce stricter guardrails when an un-mandated walk-in representative acts in person (requiring
uploaded Power of Attorney + representative ID and blocking bank-account additions/edits unless
explicitly authorized by signed digital mandate), and flag any bank account shared across multiple
TINs ( is_shared_account = true ) to require formal bank confirmation letters and elevated fraudrisk scoring.
Given an in-person walk-in representative submitting a profile edit, When they attempt to modify
refund bank details without an active high-privilege digital mandate, Then bank-account fields are
locked read-only.
Given a bank account number already active on another TIN (e.g., spouse or group treasury account),
When saved, Then the system sets is_shared_account = true , mandates a bank confirmation
attachment, and emits a risk signal.

### REG-037

Downstream Cascade Triggers (FYE, LTO Sector & Certificate Re-Issue) MUST

COMMON PRACTICE Country Pack

Normative Source & Goal: Cross-Module Lifecycle Coherence
Automatically execute downstream cascades upon approval of qualifying master-data edits: (1)
Financial Year-End (FYE) change emits a taxpayer.fye_changed event to the Filing module to
adjust return periods; (2) ISIC economic-activity change into a Country Pack strategic sector (e.g.,
mining/extractives) auto-initiates an LTO segment transfer; (3) edits to any certificate-printed field
auto-issue a fresh W3C VC 2.0 certificate superseding the prior version.
Given an approved FYE change from February 28 to December 31, When committed, Then an atomic
outbox event notifies Filing to generate the transitional stub period.
Given an approved ISIC change into a configured LTO strategic sector, When committed, Then a
Transfer Case to the Large Taxpayer Office opens automatically.

## 4.5 Tax-Type Suspension & Reactivation (REG-038 to REG-041)

### REG-038

Pre-Suspension Filing Generation & Automated Reminder / Auto-Cancel Monitor

MUST COMMON PRACTICE Country Pack

Normative Source & Goal: IMF TADAT Register Hygiene; Automated SLA Governance

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

When a taxpayer requests temporary suspension of a tax type (e.g., seasonal halt, sabbatical/study
leave, temporary cessation of trade), generate any pre-populated returns up to the expected
suspension effective date, monitor filing completion, dispatch an automated reminder at Day N
(Country Pack default: 7 days), and automatically cancel the suspension request at Day M (default:
15 days) if prerequisite returns remain unfiled.
Given a suspension request submitted with outstanding returns up to the expected effective date,
When acknowledged, Then the taxpayer receives an itemized list of prerequisite returns and a Day-7
reminder timer starts.
Given prerequisite returns remain unfiled at Day 15, When the daily SLA worker runs, Then the request
transitions to AUTO_CANCELLED and a cancellation notice is dispatched.

### REG-039

Six-Step Suspension Clearance Case & Account Lock MUST COMMON PRACTICE

Country Pack

Normative Source & Goal: Cross-Module Clearance & Revenue Risk Control
Upon Supervisor approval to initiate suspension, open a governed Clearance Case, lock the tax-type
sub-account into PENDING_SUSPENSION (blocking new maintenance/transfer requests while
permitting revised returns and payments), and execute automated gates: (1) check unclosed
Audit/Enforcement cases; (2) check un-posted returns (dispatching TPNs to return officers with
Day-2 manager escalation); (3) check account balance (Credit → Refund TPN to Accounting; Debit
→ payment notice + Day-30 auto-enforcement handoff); (4) lock account; (5) four-eyes final
suspension approval; (6) notify taxpayer and pause future Filing obligations.
Given a tax type in PENDING_SUSPENSION , When an un-posted return sits unprocessed for more
than 2 business days, Then the SLA engine escalates a TPN alert to the Return Processing Manager.
Given all clearance gates pass and Supervisor approves final suspension, When committed, Then the
tax type transitions to SUSPENDED and Filing halts new return generation.

### REG-040

Time-Bound Dormancy & Study-Leave Reactivation Monitors SHOULD

COMMON PRACTICE Country Pack

Normative Source & Goal: IMF TADAT P1-1 Dormancy & Reactivation Governance
Attach configurable expiry dates to reason-coded suspensions (e.g., temporary study leave max 36
months, seasonal halt max 6 months) and run an automated dormancy monitor that alerts both the
taxpayer and a Case Officer prior to expiry (default 30 days ahead) to either reactivate obligations,
extend with fresh evidence, or transition to deregistration.
Given an individual tax type suspended for Study Leave with a 36-month Country Pack ceiling, When
35 months elapse, Then the monitor dispatches a reactivation-due notice and opens a Case Officer

review task.
Given no extension or deregistration is filed by expiry, When the expiry date arrives, Then the system
flags the account for review or auto-reactivation per Country Pack policy.

### REG-041

Fixed Core

Tax-Type Reactivation & Obligation Re-Instatement MUST COMMON PRACTICE

Normative Source & Goal: Filing Obligation Continuity

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Allow a SUSPENDED tax type to be reactivated (taxpayer-initiated or authority-initiated upon
resuming economic activity) with Supervisor approval, validating current addresses/bank details,
setting the reactivation effective date, and emitting a tax_type.reactivated event to Filing to
regenerate return schedules cleanly without duplicate historical periods.
Given a suspended VAT account whose owner resumes taxable supplies, When reactivation is
approved with an effective date, Then status returns to ACTIVE and Filing resumes return generation
from that period forward.
Given a reactivated tax type, When completed, Then an updated Tax-Type Registration Certificate
(W3C VC 2.0) is issued.

## 4.6 Taxpayer & Tax-Type Deregistration (REG-042 to REG-045)

### REG-042

External Registry Pre-Deregistration Verification MUST BODY STANDARD

Country Pack

Normative Source & Goal: IMF TADAT P1-1; Inter-Agency Civil & Corporate Dissolution Verification
Before approving taxpayer or compulsory tax-type deregistration (due to death, company
liquidation/dissolution, permanent emigration, or cessation below VAT threshold), verify the
underlying legal event against the authoritative Business Registry (dissolution/strike-off status) or
Civil Registry (death certificate) via adapter or mandatory documentary proof.
Given a corporate taxpayer requesting full deregistration for liquidation, When captured, Then the

Business Registry adapter verifies liquidation/dissolution status or mandates an uploaded liquidator
certificate.
Given an individual deregistration for death, When Civil Registry confirms deceased status, Then the
estate executor details link automatically to the deregistration case.

### REG-043

Deregistration Obligation Truncation & Intervening Final Return Generation MUST

COMMON PRACTICE Country Pack

Normative Source & Goal: Filing PRD v1.2 Alignment; Final-Period Assessment Accuracy
Upon opening a Deregistration Clearance Case, emit an atomic obligations.truncate command
to the Filing module instructing it to: (1) cancel all future return periods starting after the
deregistration effective date; (2) truncate the active period's period_to to the exact effective
date; and (3) generate any missing intervening final returns with a statutory due date of
current_date + N days (Country Pack default: 10 calendar days).
Given a taxpayer with monthly VAT filing deregistering effective June 18, When the deregistration
case opens, Then July+ periods cancel, June's period truncates to June 1–18, and the final June return

issues with a +10-day due date.
Given the deregistration request is subsequently rejected or withdrawn, When rolled back, Then Filing
receives an obligations.restore event to reinstate standard periods.

### REG-044

Multi-Module Pre-Deregistration Clearance Gates & TPN Escalation MUST

COMMON PRACTICE Country Pack

Normative Source & Goal: Multi-Module Clearance & Anti-Revenue-Leakage Controls

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Execute three mandatory automated clearance gates before any taxpayer or tax type can finalize
deregistration: (1) Unclosed Cases Gate (query Audit, Objections, and Enforcement; dispatch TPNs
to case owners and re-check daily); (2) Outstanding Returns Gate (verify all truncated/final returns
are filed and posted; dispatch taxpayer notice + return-officer TPNs); and (3) Account Balance Gate
(Zero passes; Credit dispatches Refund TPN to Accounting; Debit dispatches Statement + Payment
Notice with configurable small-balance write-off tolerance or Enforcement handoff).
Given a deregistering taxpayer with an open Audit case and a debit VAT balance, When clearance
runs, Then finalization is blocked, TPNs route to the Audit officer and Collections, and a Statement of
Account is sent to the taxpayer.
Given a taxpayer with a net credit balance and zero open cases/returns, When the Balance Gate runs,
Then a Refund TPN routes to Accounting and deregistration completes once the refund clears (or per
Country Pack post-deregistration refund rule).

### REG-045

Deregistration Account Lock, Final Approval & Permanent Archival MUST

BODY STANDARD Fixed Core

Normative Source & Goal: IMF TADAT P1-1; Formal Cessation & Statutory Record Retention
Lock the taxpayer/tax-type in PENDING_DEREGISTRATION throughout clearance, require four-eyes
Case Officer submission plus Supervisor approval to transition to DEREGISTERED (or terminal
DECEASED / LIQUIDATED / MERGED ), revoke active W3C VC 2.0 certificates via Bitstring Status List,
preserve full historical records read-only for the statutory retention period (default 10 years), and
issue a formal Deregistration Certificate.
Given all clearance gates show PASSED , When Supervisor approves final deregistration, Then status
commits to DEREGISTERED , all active credentials revoke immediately, and a Deregistration Notice is
dispatched.
Given a deregistered taxpayer, When public TIN lookup ( REG-019 ) is queried, Then it explicitly
returns status DEREGISTERED with effective date so trading partners stop claiming invalid VAT input
credits.

## 4.7 Inter-Office & Segment Transfer (REG-046 to REG-047)

### REG-046

Jurisdiction & Segment Transfer Initiation with Address Verification MUST

COMMON PRACTICE Country Pack

Normative Source & Goal: IMF LTO & Regional Office Administration
Support both taxpayer-initiated transfers (relocation to a new tax district) and authority-initiated
transfers (promotion/demotion between LTO, MTO, and STO segments), validating new
physical/business addresses against external Business Registry or geospatial district polygons
before opening a Transfer Clearance Case.
Given a business relocating headquarters to another regional catchment, When the transfer request is
captured, Then the system validates the new district polygon and routes to the losing office
Supervisor for approval.
Given an automatic LTO promotion triggered by REG-013 or REG-037 , When initiated, Then the
Transfer Case opens with pre-populated target LTO office metadata.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

### REG-047

Transfer Clearance Gates, Digital Dossier Handover & Receiving-Office Activation

MUST COMMON PRACTICE Country Pack

Normative Source & Goal: Digital-First Inter-Office Handover & Clearance
Execute pre-transfer clearance (unclosed-case check and un-posted return check), lock the
taxpayer into PENDING_TRANSFER , transition to TRANSFERRED upon losing-office Supervisor
approval with instant digital dossier & DMS attachment handover, and require explicit ReceivingOffice acceptance (receiving-office sign-off) to restore status to ACTIVE and re-issue the
Registration Certificate if the address changed. Optional non-blocking physical-archive barcode
tracking is supported for administrations transitioning from paper files.
Given a transfer approved by the losing office, When the digital dossier transmits, Then the taxpayer

enters TRANSFERRED and immediately appears in the receiving office's Acceptance Queue without
waiting on physical mail.
Given the receiving office accepts the taxpayer, When committed, Then home_office_id updates,
status restores to ACTIVE , and if address changed, an updated certificate issues automatically.

## 4.8 Channels, Credentials, Interoperability & Register Hygiene (REG-014–019,
REG-022, REG-048–050)

### REG-014

Fixed Core

Full Lifecycle State Machine & Event Propagation MUST BODY STANDARD

Normative Source & Goal: IMF TADAT P1-1; OECD TA 3.0
Enforce deterministic, guarded state transitions across Taxpayer, Tax-Type, Application,
Maintenance, Clearance, and Credential lifecycles, emitting versioned CloudEvents to all
downstream modules on every committed state change.
Given any API call attempting an illegal state jump (e.g., DRAFT directly to DEREGISTERED ), When
processed, Then the core rejects it with ERR_INVALID_STATE_TRANSITION .
Given a valid state transition, When committed in PostgreSQL, Then the corresponding CloudEvent
writes atomically to domain_events_outbox .

### REG-015

Unified Self-Service Portal & Assisted Low-Bandwidth Channels MUST

BODY STANDARD Country Pack

Normative Source & Goal: OECD TA 3.0; DPGA Accessibility; ATAF Informal-Sector Inclusion
Expose a single OpenAPI 3.1 backend powering a WCAG 2.1 AA responsive web portal, lowbandwidth mobile/USSD registration flows for micro/informal taxpayers, and an offline-first Assisted
Field Capture Kit (inspired by MOSIP's offline registration client) that queues signed packets for sync
when connectivity returns.
Given a field officer operating in a rural area without connectivity, When they capture a micro-trader
registration, Then the client validates Country Pack schema rules locally, encrypts the packet, and
syncs idempotently upon reconnection.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Given a micro-enterprise registering via USSD/low-bandwidth mobile web, When submitted, Then
payload size stays under 50 KB per screen and completes end-to-end without JavaScript-heavy
dependencies.

### REG-016

Tax Agents & Scoped Delegated Mandates MUST COMMON PRACTICE Country Pack

Normative Source & Goal: OECD TA 3.0 (Trusted Intermediaries); Statutory Representative & Tax Agent
Governance

Allow taxpayers to grant, inspect, modify, and instantaneously revoke time-bound, tax-type-scoped,
and action-scoped digital mandates to registered Tax Practitioners, Public Officers, Accounting
Officers (with verified practice numbers), Bookkeepers, and Trustees.
Given a taxpayer granting a CPA a mandate limited to VAT & PAYE viewing and filing until 2027-12-31,
When the CPA attempts to edit refund bank details or CIT profile, Then the API returns HTTP 403
Forbidden.
Given the taxpayer revokes a mandate in self-service, When committed, Then active agent tokens
invalidate within 5 seconds.

### REG-017

Maker-Checker, Jurisdiction Scoping & Compulsory Actions MUST

BODY STANDARD Country Pack

Normative Source & Goal: IMF TADAT POA 9 (Accountability); Internal Control & Segregation of Duties
Enforce four-eyes maker-checker approval on all high-impact operations (registration approval,
duplicate merge, Tier 2/3 profile edits, force registration, suspension, deregistration, transfer) and
strict ABAC jurisdiction/segment scoping so regional officers cannot view or modify LTO or out-ofdistrict dossiers without explicit break-glass authorization.
Given a regional officer querying an LTO taxpayer outside their office scope, When requested, Then

access is denied and logged unless an audited break-glass grant is active.
Given an officer who captured a registration attempts to call the Approve endpoint, When processed,
Then the core rejects it with ERR_SELF_APPROVAL_FORBIDDEN .

### REG-018

Registration Risk Profiling & Joint Customs–Tax Alerts MUST BODY STANDARD

Country Pack

Normative Source & Goal: IMF TADAT POA 2; WCO SAFE Framework; Anti-Missing-Trader VAT Fraud
Compute a deterministic (CEL) plus pluggable ML risk score at registration and high-risk
modification—evaluating signals such as shared bank accounts, shared physical addresses across
unrelated entities, disqualified/phoenixing directors, young/high-risk UBOs, and rapid VAT-refund
sector entry—and push high-risk alerts to Compliance and Customs risk engines.
Given a new VAT applicant whose director was linked to two liquidated debtor companies and uses a
shared bank account, When scored, Then risk tier sets to HIGH , triggering mandatory pre-

registration site-visit verification and a joint Customs risk alert.
Given an automated risk score, When reviewed by a Supervisor, Then every contributing rule factor is
displayed transparently (contestable automated decision per OECD TA 3.0).

### REG-019

Public TIN / VAT Validity Lookup (EU VIES Pattern) MUST BODY STANDARD

Country Pack

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Normative Source & Goal: EU VIES Pattern; OECD VAT Fraud Prevention; B2B Invoice Integrity
Expose a rate-limited, privacy-preserving public API and web lookup allowing suppliers, buyers,
banks, and procurement portals to verify whether a TIN or VAT number is currently ACTIVE ,
SUSPENDED , or DEREGISTERED and confirm the registered legal/trade name without exposing PII
(no DOB, address, or bank details), returning a signed verification consultation reference.
Given a B2B buyer querying a supplier's VAT number, When invoked, Then the API returns active

status, registered business name, VAT effective date, and a timestamped verification token in under
200ms.
Given an individual TIN lookup, When queried publicly, Then Country Pack privacy controls mask full
name/PII and return strictly boolean validity + status.

### REG-022

DPG Open Data Extraction, TADAT Analytics & Migration Toolkit MUST

CIVICLEVY REC Fixed Core

Normative Source & Goal: DPGA Standard; IMF TADAT POA 1 Evidence Pack
Provide CLI and API utilities to export anonymized aggregate register statistics
(active/dormant/deregistered counts by segment, ISIC sector, tax type, and gender/age bands for
policy analysis), generate one-click TADAT POA 1 diagnostic packs, and run idempotent bulk-data
migration imports with pre-flight validation reports.
Given a TADAT assessment team requesting POA 1 evidence, When the diagnostic pack executes,
Then it outputs active-base ratios, duplicate-resolution metrics, and third-party match rates with zero
PII exposure.
Given a migration CSV/JSON batch containing malformed TINs or duplicate IDs, When dry-run
validates, Then errors are itemized by row without mutating production tables.

### REG-048

Verifiable Digital Registration Certificates (W3C VC 2.0 + QR) MUST

BODY STANDARD Country Pack

Normative Source & Goal: W3C Verifiable Credentials Data Model v2.0 (May 2025); Bitstring Status List
v1.0

Issue Registration Certificates, Tax-Type Certificates, Diplomatic VAT Refund Certificates, and
Deregistration Notices as both accessible PDFs and cryptographically signed W3C Verifiable
Credentials v2.0 (EdDSA / JOSE proof) with embedded QR codes verifiable offline or against a W3C
Bitstring Status List v1.0 revocation endpoint.
Given a taxpayer completes registration or updates a certificate-printed field, When issued, Then the
system signs a W3C VC 2.0 payload, embeds a scannable QR on the PDF, and flips any superseded
certificate's bit in the Bitstring Status List.
Given a bank or procurement officer scanning the QR code, When verified, Then cryptographic
authenticity and real-time revocation status confirm without manual phone calls to the revenue
authority.

### REG-049

Event-Driven Outbox & Cross-Module Task Propagation (TPN) Engine MUST

CIVICLEVY REC Fixed Core

Normative Source & Goal: CloudEvents 1.0 Reliability; Event-Driven Tax Architecture

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Use a PostgreSQL transactional outbox emitting CloudEvents 1.0 messages and standardized CrossModule Task Propagation Notices (TPNs) to Filing, Accounting, Refunds, Audit, and Enforcement,
with idempotency keys, dead-letter queues, and SLA escalation timers.
Given a deregistration case requiring a Credit Refund action from Accounting, When the Balance Gate
triggers, Then an idempotent registry.tpn.refund_clearance event commits atomically with the
case state and retries until acknowledged.
Given a downstream module experiences temporary downtime, When connectivity restores, Then
queued outbox events deliver in-order with zero lost obligation updates.

### REG-050

Customs–Tax Unified Trader & AEO/EORI Synchronization MUST BODY STANDARD

Country Pack

Normative Source & Goal: WCO Data Model v3/v4; WCO SAFE Framework (AEO); UNCTAD ASYCUDA
World

Synchronize trader master profiles, active/suspended/deregistered status, importer/exporter
classifications, Authorized Economic Operator (AEO) tiers, customs-broker mandates, and WCO
Data Model Party/Address/Communication objects bidirectionally with Customs (ASYCUDA World,
Single Window, or national clearance systems).
Given a taxpayer's VAT or Customs trader status is suspended for non-compliance or deregistered,
When committed, Then a real-time webhook/event notifies Customs within 60 seconds to hold new
import declarations.
Given Customs grants AEO Tier-1/Tier-2 status to a trader, When synced back to CivicLevy, Then the
trader's risk profile updates to reflect AEO trusted-trader standing.
5. Canonical PostgreSQL Data Model & Standards Crosswalk

The CivicLevy Taxpayer Registry uses a normalized 24-table PostgreSQL 16+ schema designed
around three invariants: (1) immutable UUIDv7 surrogate primary keys decoupled from the
business-facing checksummed TIN; (2) bitemporal validity ( valid_range daterange +
recorded_at timestamptz ) enabling exact point-in-time historical reconstruction for audit and
appeals; and (3) versioned JSONB Country Pack extension columns ( pack_ext jsonb validated
against Country Pack JSON Schema) so jurisdictional attributes never require core schema forks.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2
Subtypes (1:1)

• individuals (DOB, spouse)
• legal_entities (LEI, FYE)
• trusts_and_estates

Identity & Location (1:N)

• taxpayer_identifiers (ID/EORI)
• addresses (ISO 3166 + geo)
• contact_channels · branches

Ownership & Mandates

• related_parties_ubo (BODS)
• representative_mandates
• business_successions

Financial & Trade (1:N)

• bank_accounts (shared flag)
• trade_names (DBA aliases)
• isic_activities (Rev. 5)

taxpayers (Master Root)
PK taxpayer_id (UUIDv7)
UQ tin (Checksummed)
entity_type · segment · status
home_office_id · valid_range

Tax Obligations (1:N)

• tax_type_registrations (FIN)
• diplomatic_refund_certs
• filing_frequency_overrides

Workflow & Field Diffs

• registration_applications
• maintenance_requests
• maintenance_field_diffs

Clearance & Transfers

• clearance_cases (Susp/Dereg)
• clearance_gate_checks
• transfer_cases

Vault, VCs & Audit

• attachments_vault (SHA-256)
• issued_credentials (W3C VC)
• domain_events_outbox

Figure 2: Canonical 24-Table PostgreSQL Entity-Relationship Architecture — centered on the immutable
UUIDv7 taxpayer root with bitemporal effective-dating, BODS v0.4 ownership graph, field-level diffing, and
transactional CloudEvents outbox.

## 5.1 Canonical 24-Table Schema Specification
Table Name

Domain
Group

taxpayers

Identity
Root

taxpayer_ident

Identity
Keys

ifiers

individuals

Entity
Subtype

Key Columns & Constraints

Purpose & Bitemporal /
Integrity Rules

, tin Master taxpayer root. TIN
permanently non-reusable;
(UQ) , entity_class ,
optimistic concurrency via
iso_elf_code , segment_code ,
row_version ;
home_office_id , status ,
bitemporal history table
risk_tier , pack_ext (JSONB)
mirrored via trigger.
id (PK) , taxpayer_id (FK) ,
Supports multi-identifier
binding and historical ID
id_type (NAT_ID, PASSPORT,
CO_REG, LEI, EORI, MOSIP_TOKEN), archival (e.g., passport
superseded by national ID
id_value , issuing_country
per REG-035 ). Unique
(ISO 3166-1) ,
index on active
verified_status , valid_range
deterministic keys.
taxpayer_id (PK/FK) ,
Natural person subtype.
Links spouse record for
given_names , family_name ,
joint-account/household
dob , gender_code ,
checks; vital status syncs
citizenship_iso ,
from Civil Registry ( REGresidency_status ,
arrival_date , marital_status , 004 ).
spouse_taxpayer_id (FK) ,
taxpayer_id (UUIDv7 PK)

deceased_date

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Table Name
legal_entitie
s

Domain
Group

Entity
Subtype

Key Columns & Constraints
,

Purpose & Bitemporal /
Integrity Rules

Companies, SOEs,
,
, partnerships, and NGOs.
Validates ISO 17442 LEI
incorporation_date ,
commencement_date , fye_month , check digits and triggers
Filing cascades on FYE
fye_day , parent_tin ,
updates ( REG-037 ).
parent_country_iso , lei_code
(CHAR 20) , turnover_band ,
taxpayer_id (PK/FK)
legal_name incorporation_no

crs_class

Legal arrangements under
FATF R.25. Enforces at
ates
trust_name , trust_reg_no ,
least one active Trustee
trust_type , deed_date ,
and Beneficiary in
governing_country_iso ,
related_parties_ubo
deceased_taxpayer_id (FK)
before approval.
branches
Establishme branch_id (PK) , taxpayer_id Physical establishments
nts
and regional outlets
(FK) , branch_code ,
branch_name , address_id (FK) , operating under one
master TIN ( REG-031 ).
district_code , isic_code ,
status , valid_range
trade_names
Trade
trade_name_id (PK) ,
Multiple Doing-BusinessAliases
taxpayer_id (FK) , trade_name , As (DBA) names indexed
with PostgreSQL
trade_reg_no , is_primary ,
pg_trgm for fuzzy
valid_range
duplicate detection ( REG010 ).
isic_activitie Activity
id (PK) , taxpayer_id (FK) ,
Primary and secondary
Coding
economic activities coded
s
isic_rev (4 or 5), isic_code ,
to UNSD ISIC Rev. 5 (4is_primary , valid_range
digit class) with Rev. 4
crosswalk; drives LTO
sector auto-routing.
addresses
Locations address_id (PK) , taxpayer_id UN/CEFACT & ISO 3166-2
aligned addresses;
(FK) , addr_type (PHYSICAL,
geospatial district lookup
POSTAL, REGISTERED, FOREIGN),
supports automated
line1..3 , city ,
subdivision_iso , country_iso , office/catchment
assignment ( REG-046 ).
postal_code , geo_point ,
trusts_and_est

Entity
Subtype

taxpayer_id (PK/FK)

,

valid_range

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Table Name
contact_channe
ls

Domain
Group

Communica
tions

Key Columns & Constraints
,
,
(EMAIL,
MOBILE_SMS, LANDLINE,
WHATSAPP), value ,
is_verified , preferred_lang ,

contact_id (PK) taxpayer_id
(FK) channel_type

Purpose & Bitemporal /
Integrity Rules

Tier-1 self-service editable
with OTP verification
( REG-021 ); powers multichannel notification
delivery.

opt_in_digital

AES-256-GCM encrypted
account numbers + blind
HMAC index to detect
branch_code , account_no_enc ,
shared accounts across
account_hash , currency_iso ,
TINs ( REG-036 );
holder_name ,
mandatory for business
is_shared_account ,
refund accounts.
kyc_status , valid_range
related_partie Ownership
rel_id (PK) ,
Full FATF R.24/25 & Open
Graph
Ownership BODS v0.4
s_ubo
subject_taxpayer_id (FK) ,
graph supporting
party_taxpayer_id (FK) ,
direct/indirect ownership
role_type (UBO, SHAREHOLDER,
chains and profit-sharing
DIRECTOR, PARTNER, TRUSTEE,
percentages.
SETTLOR, BENEFICIARY),
ownership_pct , voting_pct ,
control_nature , is_pep ,
bods_statement_id ,
bank_accounts

Financial
KYC

,

bank_acct_id (PK)
taxpayer_id (FK) bank_bic

,

,

valid_range

representative
_mandates

Delegation

, taxpayer_id
(FK) , agent_taxpayer_id (FK) ,
rep_role (PUBLIC_OFFICER,
ACCOUNTING_OFFICER,
TAX_AGENT, BOOKKEEPER,
CUSTOMS_BROKER),
practice_no ,
scoped_tax_types[] ,
permissions[] , valid_range ,
mandate_id (PK)

Time-bound, leastprivilege delegated
mandates ( REG-016 );
instant revocation
invalidates active API
tokens.

revoked_at

business_succe
ssions

Continuity

Tracks going-concern
acquisitions, mergers, and
successor_taxpayer_id (FK) ,
predecessor_taxpayer_id (FK) , incorporations ( REG-030 )
for VAT continuity and
predecessor_fin ,
anti-phoenixing alerts.
succession_type ,
transfer_date ,
transfer_value , currency_iso
succession_id (PK)

,

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Table Name
tax_type_regis
trations

Domain
Group

Tax
Obligations

Key Columns & Constraints
,

Purpose & Bitemporal /
Integrity Rules

Authoritative taxobligation sub-accounts
,
,
(CIT, PIT, VAT, PAYE,
sub_account_fin , status ,
effective_from , effective_to , Digital VAT, Customs).
Emits activation,
filing_frequency ,
suspension, and truncation
is_provisional , vat_basis ,
events to Filing.
submission_source , pack_ext

reg_id (PK) taxpayer_id
(FK) tax_type_code

(JSONB)
diplomatic_ref
und_certs

Exempt
Regimes

, taxpayer_id
(FK) , cert_serial_no (UQ) ,
accreditation_ref ,
valid_range , refund_ceiling ,
cert_id (PK)

Manages Diplomatic & PIO
VAT Refund Certificates
( REG-029 ) synchronized
with the Refunds module.

status

registration_a
pplications

Onboarding

, app_ref_no (UQ) , Full onboarding workflow
envelope supporting draft
channel , submission_source ,
save/resume, single-issue
status , payload_jsonb ,
receipt tracking, duplicate
dedup_score , risk_score ,
hold, and legal-advice
receipt_issued_at ,
hold.
captured_by , controller_id ,
legal_officer_id ,
app_id (PK)

approved_by
maintenance_re
quests

Maintenanc
e

,

req_id (PK) taxpayer_id
(FK) request_type

,

,
, status ,
is_rep_in_person ,
commissioner_required ,
captured_by , approved_by ,
risk_tier

Partial unique index on
lock_key enforces
atomic concurrent-request
locking ( REG-032 ) at the
database level.

lock_key (UQ WHERE OPEN)
maintenance_fi
eld_diffs

clearance_case
s

Audit Diffs

Clearance

, req_id (FK) ,
entity_table , entity_pk ,
field_path , old_value_json ,
new_value_json ,

Immutable field-level delta
log powering Supervisor
side-by-side diff review
and automatic certificate
re-issuance ( REG-033 ,
triggers_cert_reissue
REG-037 ).
case_id (PK) , taxpayer_id
Orchestrates Suspension
and Deregistration
(FK) , tax_type_reg_id (FK) ,
lifecycles with Day-7/15
case_type (SUSPENSION,
auto-cancel and 36-month
DEREG_TP, DEREG_TT),
dormancy/study-leave
reason_code , effective_date ,
monitors ( REG-038 –
status , reminder_sent_at ,
045 ).
auto_cancel_at ,
diff_id (PK)

reactivation_due_at

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Table Name
clearance_gate
_checks

Domain
Group

Key Columns & Constraints

Clearance
Gates

, case_id (FK) ,
(EXT_REG,
OBLIG_TRUNC, OPEN_CASES,
RETURNS, BALANCE),
gate_status ,
blocker_summary_json ,
tpn_dispatched_at ,
escalated_at ,
gate_id (PK)
gate_type

Purpose & Bitemporal /
Integrity Rules

Tracks each automated
clearance gate, TPN
dispatch, Day-2 manager
escalation, and Day-30
enforcement handoff.

last_checked_at

transfer_case
s

attachments_va
ult

issued_credent

&

ials
domain_events_

Transfers

,

Governs inter-office and
LTO/MTO/STO transfers
with instant digital dossier
to_office_id , from_segment ,
handoff and optional nonto_segment , trigger_source ,
status , receiving_officer_id , blocking paper barcode
tracking ( REG-046 –
physical_archive_barcode
047 ).
doc_id (PK) ,
Tamper-evident digital
document store (S3owner_entity_type ,
compatible object vault)
owner_entity_id ,
with SHA-256 integrity
doc_type_code , storage_uri ,
hashes and mandatory
sha256_digest , barcode_ref ,
document checklist
archived_at , uploaded_by
enforcement.
Credentials: cred_id ,
W3C VC 2.0 digital
taxpayer_id , vc_type , vc_jwt , certificates with Bitstring
Status List revocation
bitstring_index , status .
Outbox: event_id , event_type , ( REG-048 ) and atomic
CloudEvents transactional
aggregate_id , payload_jsonb ,
outbox ( REG-049 ).
idempotency_key ,
transfer_id (PK) taxpayer_id
(FK) from_office_id

,

Document
Vault

VCs &
Events

outbox

,

published_at

## 5.2 International Standards Data Crosswalk
CivicLevy Domain WCO Data Model Open Ownership ISO / UN
v3/v4
BODS v0.4
Standards
Master TIN &
Trader ID

Legal Entity &
Form
Economic Activity

Party.ID
TraderID

List 3055)

/
(Code

(tax scheme)

ISO 7064 Mod 9710 check digit

+
3166-1)

TIN
issuedBy

(ISO

ISO 17442 LEI; ISO OrganisationPa
(
) 20275 ELF
rty_Type
EconomicActivi
sector (ISIC
UNSD ISIC Rev. 5 Active vs. Passive
(4-digit)
NFE classification
tyCode
taxonomy)
Party.Name
RoleCode

/

identifiers[].
id

OECD CRS / AEOI

EntityStatemen
t entityType

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

CivicLevy Domain WCO Data Model Open Ownership ISO / UN
v3/v4
BODS v0.4
Standards
Beneficial
Ownership

AEO Compliance
Party / Officer

ISO 3166-1
Nationality /
+
RelationshipSt Residence
atement +
PersonStatemen
t

OECD CRS / AEOI
ControllingPer
son

(FATF
R.24/25)

PEPStatusDetai

ls

Addresses &
Geolocation

Address.Line
CityName

,

,

addresses[].co
untry

,

CountryCode

postCode

UN/CEFACT Core
Components; ISO
3166-2

/

AddressFix
CountryCode

6. Lifecycle State Machines & Transition Guard Matrices

CivicLevy enforces six deterministic state machines inside the Go domain layer. Every transition is
protected by explicit pre-condition guards, role/SoD checks, and atomic outbox event emission.
Intermediate locked states ( PENDING_SUSPENSION , PENDING_DEREGISTRATION ,
PENDING_TRANSFER ) guarantee that revenue-critical clearances cannot be bypassed by parallel
profile edits while still allowing taxpayers to file final/revised returns and remit outstanding balances.
TAXPAYER MASTER LIFECYCLE STATE MACHINE

Receiving Office Accepts → ACTIVE

Auto-Dormancy / Suspend

DRAFT

Approve

ACTIVE

Full Obligations

DORMANT

Non-Filer / Study

PENDING_TRANSFER

TRANSFERRED

PENDING_DEREG

DEREGISTERED

Account Locked

Deregistration Request

Clearance Gates

Awaiting Receipt

Zero Future Filing

TERMINAL

Deceased/Merged

Guard: TIN is permanently non-reusable across all terminal states. Pending locks block new requests while permitting final returns & payments.

Figure 3: Taxpayer Master Lifecycle State Machine — unifying TADAT POA 1 dormancy hygiene with lockedaccount clearance transitions for transfers and deregistration.
AUTOMATED PRE-DEREGISTRATION & SUSPENSION CLEARANCE PIPELINE (CAM ORCHESTRATION)
1. External Verify
Civil / Business
Registry Check
REG-042

2. Adjust Filings

Truncate period_to
Cancel future
REG-043

3. Case Gate

Check Audit &
Enforcement TPN
REG-044

4. Returns Gate
Un-posted / Due
Day-7/15 Monitor
REG-038/039

5. Balance Gate

Cr → Refund TPN
Dr → 30d Enforce
REG-039/044

6. Lock & Finalize
4-Eyes Approval
Emit CloudEvent
REG-045

Event-Driven SLA Escalations (Country Pack Configurable):

• Daily automated gate re-check • Day-2 supervisor escalation for un-posted returns • Day-7 reminder & Day-15 auto-cancel • Day-30 debit enforcement handoff

Figure 4: Automated Six-Step Clearance Pipeline — governing suspension, deregistration, and transfer
clearances via a configurable, event-driven Country Pack orchestration engine.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

## 6.1 Consolidated State Machine Transition Guard Matrix
State
Transition (From → Authorized Mandatory Pre-Condition Emitted
Machine
To)
Role
Guards
CloudEvent
Registration DRAFT_CAPTURE → System (Auto) Deterministic ID/RegNo
app.duplicat
Application DUPLICATE_HOLD
match OR fuzzy score ≥ e_held
Registration
Application
Registration
Application
Registration
Application
Taxpayer
Master
Taxpayer
Master
Taxpayer
Master
Taxpayer
Master

Country Pack block
threshold ( REG-010 ).
DUPLICATE_HOLD
Deduplication Controller signs
app.duplicat
Controller
NOT_DUPLICATE
→ SUBMITTED
e_cleared
disposition with
mandatory justification
( REG-024 ).
SUBMITTED →
Registration Legal query text attached; app.legal_ho
Supervisor application SLA timer
LEGAL_ADVICE_HO
ld_opened
switches to Legal Hold
LD
bucket ( REG-025 ).
SUBMITTED →
Registration Maker ≠ Checker (SoD); taxpayer.reg
Supervisor external verify passed or istered
APPROVED
overridden; mandatory
UBO/Trustee fields
complete.
ACTIVE →
System
Zero filings & zero
taxpayer.dor
Scheduler / economic signals for
DORMANT
mant
Case Officer Country Pack dormancy
window (default 24
months) OR all tax types
suspended.
ACTIVE →
Losing Office Address verified; Transfer taxpayer.tra
Supervisor Case opened; concurrent nsfer_locked
PENDING_TRANSFE
maintenance lock acquired
R
( REG-046 ).
TRANSFERRED →
Receiving
Digital dossier accepted; taxpayer.tra
Office
home_office_id
ACTIVE
nsfer_comple
Supervisor updated; certificate reted
issued if address changed
( REG-047 ).
PENDING_DEREG → Supervisor
All 5 clearance gates
taxpayer.der
(4-Eyes)
PASSED
(External
Reg,
DEREGISTERED /
egistered
Truncated Returns, Zero
TERMINAL
Open Cases, Balance
Cleared/Written Off).

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

State
Machine
Tax-Type
Account

Transition (From → Authorized
To)
Role
→

ACTIVE
PENDING_SUSPENS

Supervisor

ION

Tax-Type
Account

SUSPENDED
ACTIVE

Maintenance
Request

PENDING_APPROVA

→

→

L
COMMISSIONER_ES

Supervisor

Supervisor /
Auto CEL

C

Clearance
Case

AWAITING_RETURN
S

Verifiable
Credential

ISSUED
SUPERSEDED

→

AUTO_CANCELLED

→

REVOKED

/

Daily SLA
Worker

System
(Atomic)

Mandatory Pre-Condition Emitted
Guards
CloudEvent
Pre-suspension returns
generated; Suspension
Case opened; blocks new
edits, allows
returns/payments ( REG039 ).
Reactivation request
approved; effective date ≥
suspension date; triggers
Filing schedule rebuild
( REG-041 ).
Triggered by statutory
exception rule (e.g., 12period VAT frequency
change per REG-028 ).
Elapsed days ≥ Country
Pack
auto_cancel_days
(default 15d) after Day-7
reminder with unfiled
returns ( REG-038 ).
Triggered on certificatefield edit, suspension, or
deregistration; flips W3C
Bitstring Status List bit
( REG-048 ).

tax_type.sus
pension_lock
ed

tax_type.rea
ctivated

maint.commis
sioner_escal
ated

clearance.au
to_cancelled

credential.r
evoked

7. Country Pack Configuration & 16-State SADC Reference
Cohort

To guarantee that CivicLevy remains genuinely country-agnostic, every statutory threshold,
identifier grammar, tax-type matrix, immutability rule, and clearance timer is packaged inside a Gitversioned, cryptographically signed Country Pack loaded at runtime without recompiling the Go
binary. Complex conditional rules (such as LTO segmentation or VAT backdating limits) execute
inside a deterministic, sandboxed Common Expression Language (CEL) engine—matching the
exact policy-execution architecture established in CivicLevy Release 2 (Filing PRD v1.2).

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

## 7.1 Declarative Country Pack Schema (YAML + CEL Excerpt)
country_pack:
iso_country: "XX"
pack_version: "2026.1.0"
default_currency: "example"
official_languages: ["en"]
ar/he/ur

# ISO 3166-1 alpha-2 (e.g., XX for the fictional Republic of Example)

# ISO 4217
# BCP-47 locales; RTL auto-enabled for

tin_policy:
length: 10
regex: "^[0-9]{10}$"
check_digit_algo: "ISO_7064_MOD_97_10"
embed_semantics: false
# Enforced false per REG-001
shared_with_customs: true
# Single TIN for Tax + Customs (REG-002)
taxpayer_rules:
immutable_legal_form_transitions:
- ["TRUST", "*"]
- ["DIPLOMAT", "*"]
- ["DIPLOMATIC_MISSION", "*"]
- ["GOVERNMENT", "*"]
mandatory_tax_types:
COMPANY: ["CIT", "PROVISIONAL_TAX"]
INDIVIDUAL_EMPLOYED: ["PIT"]
NON_RESIDENT_DIGITAL: ["SIMPLIFIED_VAT"]
ubo_threshold_pct: 25.0
# FATF R.24/R.25 default (configurable e.g.
10% for extractives)
segmentation_rules:
lto_cel: "annual_turnover >= 50000000 || isic_division in
['05','06','07','08','64','61']"
mto_cel: "annual_turnover >= 5000000 && annual_turnover < 50000000"
hysteresis_years: 2
# Prevents segment oscillation
lifecycle_and_clearance_timers:
vat_effective_date_rule: "FIRST_OF_NEXT_MONTH"
suspension_reminder_days: 7
suspension_auto_cancel_days: 15
dereg_intervening_return_due_days: 10
unposted_return_escalation_days: 2
debit_balance_enforcement_days: 30
study_leave_max_months: 36
dormancy_inactivity_months: 24
trivial_writeoff_tolerance: 50.00

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

## 7.2 Initial Reference Country Pack Cohort: 16 SADC Member States

Consistent with the SADC cohort decision established in Release 2, CivicLevy validates its Country
Pack abstraction against all 16 member states of the Southern African Development Community
(SADC), spanning Anglophone, Francophone, and Lusophone legal traditions, federal/island scale
profiles, unified vs. separate revenue/customs agencies, and diverse VAT/digital-economy regimes:
SADC Member Languages Registry / TIN & Tax- Customs Platform / Key Country Pack
State
(i18n)
Customs Profile
Integration
Variations
Angola (AO) Portuguese AGT unified NIF
ASYCUDA World
Oil/mining LTO sector
across tax & customs;
rules; Portuguese
Lusophone civil law
certificate templates
Botswana
English,
BURS unified TIN;
ASYCUDA World
Mining/diamond LTO
(BW)
Setswana strong national
routing; simplified
Omang ID linkage
non-resident VAT
Comoros (KM) French,
Small island state
ASYCUDA World
SIDS compact
Arabic,
(<100k base); RTL
deployment; RTL
Comorian Arabic + French UI
certificate rendering
DR Congo (CD) French
Large geography
ASYCUDA World
Multi-agency
(>100M pop); offlinetax/customs split
first field capture vital
(DGI/DGDA); mining
UBO 10%
Eswatini (SZ) English,
ERS unified TIN;
ASYCUDA World
Cross-border SACU
siSwati
SACU customs union
VAT/excise trader
harmonization
synchronization
Lesotho (LS) English,
RSL unified TIN;
ASYCUDA World
Low-bandwidth
Sesotho
SACU member;
USSD micro-trader
mobile/USSD informal
onboarding
focus
Madagascar French,
DGI NIF online
ASYCUDA World
Francophone legal
(MG)
Malagasy registry; island
forms (SA/SARL);
regional offices
regional transfer
rules
Malawi (MW) English,
MRA unified TIN;
ASYCUDA World
Presumptive/turnover
Chichewa National ID (NRB)
tax for micro-traders;
linkage
NRB KYC adapter
Mauritius (MU) English,
MRA highTradeNet Single
Strict FATF R.24/25
French
digitalization;
Window
UBO & CRS/LEI
CRS/AEOI & global
metadata; Pillar Two
business hub
Mozambique Portuguese AT NUIT single
Single Electronic Lusophone forms;
(MZ)
identifier across tax & Window (JUE)
extractives/LNG LTO
customs
sector triggers

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

SADC Member Languages Registry / TIN & Tax- Customs Platform / Key Country Pack
State
(i18n)
Customs Profile
Integration
Variations
Namibia (NA) English
NamRA integrated
ASYCUDA World
Full clearance gates,
tax & customs;
unified TIN & e-filing

Seychelles
(SC)
South Africa
(ZA)

English,
French,
Creole
English +
10 official

SRC island state; high ASYCUDA World
OECD Global Forum /
BO scrutiny
SARS high-scale
SARS Custom
multi-tax; mature e- Modernization
services & digital VAT

Tanzania (TZ) Swahili,

TRA unified TIN; NIDA TANCIS
biometric ID & BRELA
company sync

Zambia (ZM)

English

Zimbabwe
(ZW)

English,
Shona,
Ndebele

ZRA unified TPIN;
PACRA business
registry integration
ZIMRA unified
BP/TIN; multicurrency regime

English

ASYCUDA World
ASYCUDA World

12-period VAT
escalation,
diplomatic refund
certs
SIDS lightweight
profile; strict offshore
UBO & CRS tracking
Non-resident
electronic services
VAT; multi-language
portal; LBC
segmentation
Swahili-first UX;
mobile-money
discovery & nonresident digital tax
Mining sector LTO
routing; PACRA realtime company sync
Multi-currency
turnover threshold
evaluation in Country
Pack CEL

8. External Integrations, OpenAPI 3.1 & Notification Catalog

## 8.1 Core OpenAPI 3.1 Resource Contract

CivicLevy exposes a single versioned HTTP/JSON API ( /api/v1/ ) specified in OpenAPI 3.1. All
mutating endpoints require an Idempotency-Key header (UUIDv4), enforce optimistic locking via
If-Match ETags, and return RFC 9457 Problem Details on errors.
Endpoint Pattern
Methods Primary Function
Auth / Security Scope
/api/v1/applications
POST,
Draft save/resume, submit,
Portal User / Officer /
duplicate adjudication ( REGController / Supervisor
/api/v1/applications/{ GET,
(SoD enforced)
024 ), legal hold ( REG-025 ),
id}/actions/{action}
PATCH
approve, reject, single-issue
receipt.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

Endpoint Pattern

Methods Primary Function

/api/v1/taxpayers/{tin

GET

}
/api/v1/taxpayers/{tin
}/history?as_of=
/api/v1/taxpayers/{tin
}/contacts

PUT,
PATCH

/api/v1/taxpayers/{tin

POST,

}/maintenance-requests

GET

/api/v1/taxpayers/{tin

POST,

}/tax-types

GET

/api/v1/clearancecases

POST,
GET,

/api/v1/transfer-

PATCH

cases
/api/v1/taxpayers/{tin

GET,

}/ubo-graph

POST

/api/v1/public/verify-

GET

tin/{tin}
/api/v1/credentials/st
atus-list/{id}

Auth / Security Scope

Retrieve current or bitemporal Taxpayer / Scoped
point-in-time taxpayer master Agent / ABAC-Scoped
dossier, tax types, branches,
Officer
UBOs, and risk tier.
Tier-1 direct self-service contact Taxpayer / Authorized
channel update with OTP
Agent
verification and dual-channel
alert ( REG-021 ).
Tier-2/3 approval-gated
Taxpayer / Officer /
modifications with atomic
Supervisor /
concurrency lock ( REG-032 )
Commissioner
and field-level diffs ( REG-033 ).
Add tax type (voluntary or ex- Taxpayer / Officer /
officio force registration REG- Supervisor
026 ), reactivate suspended tax
type ( REG-041 ).
Initiate and progress Suspension, Taxpayer / Case
Deregistration, and InterOfficer / Supervisor
Office/LTO Transfer clearance
pipelines ( REG-038 – 047 ).
Manage related parties, trustees, Taxpayer / Officer /
shareholders, and export native FIU mTLS
Open Ownership BODS v0.4
JSON bundles ( REG-005 ).
Rate-limited VIES-pattern public Public (Rate-Limited /
TIN/VAT validity check ( REGAPI Key)
019 ) and W3C Bitstring Status
List v1.0 endpoint ( REG-048 ).

## 8.2 Inter-Agency & Internal Module Integration Matrix
External /
Internal System
Civil Registry /
MOSIP

Direction & Protocol &
SLA
Pattern

Data Exchanged & Resilience Behavior

Inbound ·
<3s

Company & BO
Registry

Inbound ·
<3s

Verified legal name, DOB, gender, citizenship,
vital/death status. Graceful fallback to
documentary upload if offline.
Incorporation no., legal status, directors,
registered address, dissolution status (prederegistration gate REG-042 ), UBOs.

OIDC / eSignet +
REST Webhook /
X-Road
REST JSON /
BODS v0.4 + Bulk
Sync

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

External /
Direction & Protocol &
Internal System SLA
Pattern
Customs & Single Bidirectional WCO DM v3/v4
Window
· <60s
XML/JSON +

CloudEvents
ISO 20022 / Open
Banking KYC API

Bank KYC &
Name-Match

Sync KYC ·
<5s

Filing & Returns
(Rel. 2)

Bidirectional CloudEvents
· Async
Outbox + Sync
Query API

Taxpayer
Ledger (Rel.
3)
Payments &
Refunds (Rel. 4)
Audit & Risk
(Rel. 5)
Enforcement &
Relief (Rel. 6)

Sync Query Sync Balance API
· <500ms + Refund TPN
Event
Bidirectional CloudEvents +
· Async
Task Propagation
API

AEOI / CRS &
Statistics

Outbound · OECD CRS XML +
Batch/API Anonymized
CSV/Parquet

Data Exchanged & Resilience Behavior
Bidirectional Trader ID/TIN, Importer/Exporter
status, suspension holds (<60s SLA), AEO
tier, customs-broker mandates ( REG-050 ).
Real-time account ownership name-match
and active-account check; flags shared
accounts across TINs ( REG-036 ).
Outbound: tax-type activation, FYE change,
period truncation ( REG-043 ),
suspension/reactivation. Inbound: unposted/outstanding return gate.
Inbound: net balance polarity (Cr/Dr/Zero)
per tax type. Outbound: Credit Refund
clearance TPN on suspension/deregistration.
Inbound: unclosed
Audit/Objection/Enforcement case check.
Outbound: Day-30 debit enforcement
handoff & high-risk registration alerts.
Foreign TINs, ISO 3166-1 residencies, CRS
entity types, LEI, and zero-PII ISIC Rev. 5
statistical register extracts ( REG-008 ,
022 ).

## 8.3 Event-Driven Notification & Verifiable Credential Catalog

CivicLevy consolidates all statutory taxpayer notices, operational alerts, and registration certificates
into 12 event-driven, i18n-localized notification and W3C VC 2.0 credential families managed in
the Country Pack template engine (supporting Email, SMS, Portal Inbox, WhatsApp, and Accessible
PDF/QR):
CivicLevy Template Audience
Triggering
Delivery Channels & W3C VC 2.0
Family
CloudEvent
Credential Output
1. Application Receipt Applicant /
app.submitted
Single-issue watermarked PDF receipt
& Status
Officer
+ SMS/Email tracking code;
/ returned
clarification checklist on send-back.
2. Duplicate &
Applicant
app.rejected
Email/Portal formal notice stating
Rejection Notice
statutory reason and appeal/reapplication instructions.
3. Taxpayer
Taxpayer /
taxpayer.regi
W3C VC 2.0 Credential + QRRegistration
Verifiers
embedded PDF; auto-supersedes prior
stered /
Certificate
version on name/address edit.
cert_reissue

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

CivicLevy Template Audience
Family
4. Tax-Type & Force- Taxpayer /
Reg Certificate
Verifiers

Triggering
CloudEvent
tax_type.acti
vated

5. Diplomatic VAT
Refund Certificate

Mission /
Refunds

diplomatic_ce
rt.issued

6. Contact & Profile
Change Alert

Taxpayer
(Dual-Ch)

maint.applied

/

contact.updat

ed

7. Suspension
Taxpayer
Acknowledgement &
Timers
8. Reactivation Due & Taxpayer /
Confirmation
Officer

Delivery Channels & W3C VC 2.0
Credential Output
W3C VC 2.0 Credential showing FIN,

effective date, and filing cadence;
formal statutory notice if ex-officio.
W3C VC 2.0 Credential with immunity
validity window and authorized mission
signatory.
Dual-channel security alert (old + new
email/SMS) for Tier-1; diff summary
confirmation for Tier-2/3.

Prerequisite return checklist, Day-7
/ reminder reminder, Day-15 auto-cancellation
notice, and final Suspension Notice.
/ cancelled
dormancy.expi
30-day advance expiry alert (Study
Leave/Seasonal) and updated Taxring /
Type Certificate upon reactivation.
tax_type.reac
clearance.ope

ned

tivated

9. Deregistration
Clearance Notices

Taxpayer

10. Formal
Deregistration
Certificate
11. Inter-Office / LTO
Transfer Notice

Taxpayer /
Verifiers

12. Internal TPN &
SLA Escalation

Internal
Officers

Taxpayer /
LTO

clearance.ret

/

urns_due
balance_due
taxpayer.dere
gistered

taxpayer.tran
sfer_complete
d
rejected

/

registry.tpn.
*

Itemized final/truncated returns notice
and Debit Statement of Account.

W3C VC 2.0 Deregistration Proof

confirming cessation date and
revocation of active tax certificates.
New home office / LTO relationshipmanager details, updated certificate if
address changed, or rejection reason.
Internal work-queue alerts to Return,
Audit, Refund, and Collections officers
+ Day-2 Manager SLA escalations.

9. Security, Privacy, Audit & Data Protection Requirements

A national taxpayer registry is critical sovereign infrastructure holding high-sensitivity PII, financial
accounts, and beneficial ownership networks. CivicLevy enforces defense-in-depth aligned with
OWASP ASVS Level 2, ISO/IEC 27001, the African Union Malabo Convention, and GDPR dataprotection principles balanced against statutory tax-retention mandates:
Authentication & Identity Assurance: OpenID Connect (OIDC) / OAuth2 with PKCE for all
web/mobile clients; native adapters for MOSIP eSignet, eIDAS 2.0 Wallet, and national PKI;

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

mandatory MFA step-up for Tier-3 profile edits, Commissioner approvals, and bank account
changes.
Fine-Grained RBAC + ABAC: Permissions evaluate role, office/district scope, taxpayer segment
(LTO/MTO/STO), and explicit SoD rules ( actor_id != captured_by ). Emergency break-glass
access requires time-bound justification and triggers real-time SIEM alerts.
Encryption & PII Vaulting: TLS 1.3 in transit; mTLS for all G2G and inter-module APIs; envelope
encryption (AES-256-GCM via KMS/HSM) for bank account numbers, passport/ID scans, and
biometric tokens, paired with keyed HMAC blind indexes for exact duplicate matching without
plaintext exposure.
Tamper-Evident Hash-Chained Audit Log: Every read of high-sensitivity fields (bank details,
UBO graph, VIP/HNWI dossiers) and every write/state transition appends to an append-only
PostgreSQL audit table linked via SHA-256 hash chaining, exported continuously to external
WORM storage.
Tax Secrecy & Lawful Disclosure: Inter-agency feeds (Customs, Statistics, FIU, Procurement)
operate on strict field-level data-minimization views enforced by Country Pack legal-basis
policies—Statistics receives zero PII; Public VIES lookup masks natural-person PII; FIU receives
scoped BODS v0.4 ownership graphs under statutory warrant/MOU tokens.
Data Subject Rights vs. Statutory Retention: Taxpayers can download their complete machinereadable profile and consent/mandate history via self-service. Erasure requests respect statutory
tax-record retention periods (Country Pack default: 10 years post-deregistration), archiving
records read-only rather than physically deleting audit evidence.
10. Non-Functional Requirements & Scale Envelope

CivicLevy must deploy economically for a Small Island Developing State (< 100,000 taxpayers on a
single mid-size VM) while scaling horizontally without architectural rewrites to large federal
economies (> 100 million taxpayers) using stateless Go replicas and native PostgreSQL 16
declarative partitioning.
NFR Dimension
Normative Target / SLO
Architectural Mechanism
Scale Envelope
50,000 to 150,000,000+ taxpayers; Stateless Go binary; PostgreSQL 16
2,000+ peak registration/lookup RPS hash/range partitioning on
taxpayers &
domain_events_outbox ; read
replicas for VIES/reporting.
API Latency
Public TIN Lookup p99 ≤ 150ms;
PostgreSQL B-tree + pg_trgm GIN
Taxpayer Read p95 ≤ 200ms; Dedup indexes; Redis/in-memory cache for
Check p95 ≤ 800ms
Country Pack CEL & public VIES
lookups.
Availability & DR 99.9% core availability (< 8.76h/yr); Multi-AZ PostgreSQL streaming
RPO ≤ 5 min; RTO ≤ 30 min
replication (Patroni), automated pointin-time recovery (PITR), zerodowntime schema migrations.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

NFR Dimension
Data Residency &
Sovereignty

Normative Target / SLO

100% sovereign on-premise or
national-cloud deployable; zero
external SaaS lock-in

Architectural Mechanism

Containerized single binary (OCI/Helm)
+ local PostgreSQL + S3-compatible
MinIO/Ceph; zero telemetry phonehome.
Low-Bandwidth & Portal screens ≤ 50 KB; offline-first Server-rendered progressive
Offline
rural field kit syncing over 2G/3G
HTML/HTMX or minimal JS; signed
encrypted offline registration packets
(MOSIP pattern).
Accessibility & i18n WCAG 2.1 Level AA; multi-script
Logical CSS layouts, screen-reader
UTF-8 + RTL (Arabic/Hebrew/Urdu) landmarks, Country Pack BCP-47
message bundles & localized
certificate templates.
Observability &
OpenTelemetry traces/metrics,
Structured JSON logs (PII-scrubbed),
DPGA
Prometheus /metrics , Apache-2.0 automated CI/CD conformance suite
for Country Packs, DPGA 9-indicator
SBOM
compliance.
11. IMF TADAT POA 1 Scoring Alignment Matrix

The IMF TADAT Field Guide evaluates Performance Outcome Area 1 (Integrity of the Registered
Taxpayer Base) across two high-level indicators and three scoring dimensions. Achieving an "A"
score requires verifiable, system-enforced accuracy, cleanliness, and proactive discovery—not
manual spreadsheet reconciliations.
TADAT
"A" Score Criteria (TADAT CivicLevy Enablers
Built-in Evidence Output
Dimension Field Guide)
( REG-022 )
P1-1-1
Computerized, centralized REG-001 – 005 , REG- Automated Completeness
Adequacy of database holding complete 008 , REG-012 – 013 , Scorecard (% of active
Information identity, address, economic REG-020 , REG-030 – base with verified ID, ISIC
Held
activity (ISIC), tax
Rev. 5, address, UBO, and
031 , REG-050
obligations, related
active obligations).
parties/UBOs, and linked
filing/payment status across
all core taxes; unique highintegrity TIN.
P1-1-2
Systematic, documented
REG-009 – 010 , REGDuplicate-resolution SLA
Accuracy of procedures and automated 021 , REG-024 , REG- log, dormancy transition
Information controls keep the register 032 – 045
report, Civil/Business
Held
clean of inactive, invalid,
registry verification hit
deceased, liquidated, and
rate, clearance completion
duplicate records; routine
stats.
third-party verification and
management reporting.

CivicLevy Release 1 — Taxpayer Registry PRD v1.2

TADAT
Dimension
P1-2-1

Knowledge of
Potential
Taxpayer
Base

"A" Score Criteria (TADAT
Field Guide)
Systematic, documented
initiatives using third-party
data matching (customs,
business registry,
procurement, digital
platforms, utilities) and field
drives to detect
unregistered businesses and
individuals.

CivicLevy Enablers

Built-in Evidence Output
( REG-022 )

, REG-011 ,
, REG-018 ,

Discovery Pipeline matchto-registration conversion
funnel, ex-officio forceregistration ledger, and
field-kit capture metrics.

REG-006
REG-015
REG-026

Cross-Cutting TADAT Contributions: Beyond POA 1, CivicLevy directly strengthens POA 2
(Registration Risk Profiling & Joint Customs Alerts via REG-018 ), POA 3 (Self-service portal, lowbandwidth channels, and verifiable certificates via REG-015 , REG-048 ), POA 4 (Clean active-filer
denominators via automated dormancy and deregistration truncation in REG-038 – 045 ), and POA 9

(Segregation of duties, hash-chained audit logs, and transparent automated decisions via REG-017 ,
REG-020 ).
12. Downstream Module Handoff Contracts & Roadmap

Release 1 is engineered so subsequent CivicLevy modules consume authoritative taxpayer state solely through documented HTTP APIs and CloudEvents, never via direct cross-module database table reads:

| Release / module | Registry data and events consumed | Alignment and governing guidance |
| --- | --- | --- |
| Release 2: Filing & Returns (PRD v1.2 Complete) | `tax_type.activated`, `taxpayer.fye_changed`, `obligations.truncate`, `tax_type.suspended` / `reactivated`, segment and filing frequency. | Directly aligned with FIL-001 to FIL-050 (CEL plus optional wazero WASM escape hatch for complex CIT schedules; 16-state SADC cohort). |
| Release 3: Taxpayer Ledger | Master TIN, tax-type FIN sub-accounts, verified refund bank accounts (`kyc_status`, `is_shared_account`), diplomatic refund certificates. | Responds to Registry Balance Clearance Gate (REG-039, REG-044) with Cr/Dr/Zero polarity and posts debit, credit and reversal instructions. |
| Release 4: Payments & Refunds | Verified refund bank accounts (`kyc_status`, `is_shared_account`), diplomatic refund certificates, and refund claimant references. | Generates payment orders after ledger commit, matches payments, and applies refund verification holds (FIL-022). |
| Release 5: Audit & Risk | Registration risk scores (REG-018), BODS v0.4 UBO/related-party graph, bitemporal history, business takeover records. | Blocks premature deregistration or transfer via the Unclosed Cases Clearance Gate (REG-044, REG-047). |
| Release 6: Enforcement & Relief | Active/dormant status, Day-30 debit balance handoffs from Clearance Cases, succession/predecessor links, and relief hold status queries. | Supports 90-day non-filer escalation policy (one case per taxpayer/tax-type/period; non-filer cases open at Day 91 despite penalty relief holds while collection steps remain held). |
| Cross-cutting: Customs & Single Window | Unified TIN/EORI, WCO Data Model, Party/Address/Communication objects, AEO tier, real-time suspension/deregistration holds. | WCO Data Model v3/v4, WCO SAFE Framework, and UNCTAD ASYCUDA World bidirectional integration (REG-050). |

13. Open Questions, Governance & Implementation Risks

Risk / Open
Question
Prior-System
Register
Contamination on
Migration
Inter-Agency API
Unavailability

Severity Concrete Mitigation & Recommended Default
High
High

Legal Authority for Medium
Data Sharing & BO
Physical-to-Digital Medium
Cutover Resistance
Country Pack
Governance &
Certification

Medium

Never import unverified historical TINs directly as ACTIVE . Use
the REG-022 migration toolkit to quarantine unverified or
duplicate migrated accounts into DORMANT / UNVERIFIED until reverified at next portal login or filing.
Civil and Business registries in developing markets frequently
suffer downtime. Enforce non-blocking async verification queues
( REG-009 ) with configurable documentary override so taxpayer
onboarding never stalls.
Technical adapters cannot override domestic secrecy statutes.
Require adopting administrations to map each inter-agency feed
to an explicit statutory basis in the Country Pack before enabling
sync.
Retain optional, non-blocking barcode archive tracking on
transfer_cases and attachments_vault for transitional
paper folders while eliminating physical courier bottlenecks from
state transitions ( REG-047 ).
Adopt a DPGA-aligned open governance model (inspired by MOSIP
and DHIS2) with automated CI conformance tests validating every
Country Pack YAML/CEL release against the core schema before
production deployment.

14. Verified Primary-Source Bibliography

Every international standard, empirical framework, and technical specification referenced in this PRD
is grounded in verified primary sources listed below:

CivicLevy Release 1 — Taxpayer Registry PRD v1.2
1. IMF TADAT Secretariat (2019). TADAT Field Guide (April 2019 — Performance Outcome Area 1:
Integrity of the Registered Taxpayer Base).
https://www.tadat.org/content/dam/tadat/en/assessments/TADAT%20Field%20Guide%202019%20%20English.pdf
2. IMF / UN ESCAP. IMF Tax Administration Diagnostic Assessment Tool (TADAT) Framework Overview.
https://www.unescap.org/sites/default/files/IMF%20TADAT%20Framework_0.pdf
3. OECD Forum on Tax Administration (2020). Tax Administration 3.0: The Digital Transformation of Tax
Administration. https://web-archive-storage.oecd.org/aemint-web-archive-prod/webarchive/be/bee282f71d9aea8d663a7e1418e651f4288a22d17f22bf41be845af1cfdf9f9c.pdf
4. OECD (2025). Tax Administration 2025: Comparative Information on OECD and other Advanced and
Emerging Economies (ISORA). https://www.oecd.org/en/publications/2025/11/tax-administration2025_6360fad8/full-report/assessment_19fcad5e.html
5. OECD Forum on Tax Administration. Digital Transformation Maturity Model.
https://www.oecd.org/tax/forum-on-tax-administration/publications-and-products/digitaltransformation-maturity-model.pdf
6. OECD Automatic Exchange of Information (AEOI). Common Reporting Standard (CRS) & TIN
Structure Portal. https://www.oecd.org/tax/automatic-exchange/common-reporting-standard/ and
https://www.iras.gov.sg/docs/default-source/uploadedfiles/xls/iras-crs-tin-guide.xlsx?
sfvrsn=b767150e_12
7. IMF (2026). Digitalization for Stronger Revenue Administration (How-To Notes / Departmental Paper).
https://www.elibrary.imf.org/view/journals/068/2026/009/article-A001-en.xml
8. IMF (2022). Large Taxpayer Office (LTO) and Regional Office Taxpayer Segmentation.
https://www.elibrary.imf.org/view/journals/002/2022/124/article-A001-en.xml
9. ATAF / OECD / World Bank Group. VAT Digital Toolkit for Africa (Simplified Registration for NonResident Digital Suppliers). https://ataftax.org/library/vat-digital-toolkit-for-africa/
10. ATAF (African Tax Administration Forum). African Tax Outlook (3rd Edition) & Annual Report 2024.
https://www.rra.gov.rw/fileadmin/user_upload/african_tax_outlook_2018_3rd_edition.pdf and
https://ataftax.org/wp-content/uploads/2025/07/ATAF_AnnualReport_2024_ENG_FINAL_070725_DIGITAL_compressed-1.pdf
11. UNCTAD (2024). Indirect Taxation of E-Commerce and Digital Trade.
https://unctad.org/system/files/official-document/dtlecde2024d2_en.pdf
12. FATF (2023 / 2024). Beneficial Ownership Transparency — Guidance on Recommendation 24 (Legal
Persons, March 2023) and Recommendation 25 (Legal Arrangements, March 2024). https://www.fatfgafi.org/en/topics/beneficial-ownership.html and https://www.fatfgafi.org/en/publications/Fatfrecommendations/Guidance-Beneficial-Ownership-Transparency-LegalArrangements.html
13. Open Ownership (June 2024). Beneficial Ownership Data Standard (BODS) v0.4 Schema Reference.
https://standard.openownership.org/en/latest/standard/reference.html and
https://www.openownership.org/en/blog/an-open-solution-for-interoperability-the-launch-of-version04-of-the-beneficial-ownership-data-standard/

CivicLevy Release 1 — Taxpayer Registry PRD v1.2
14. World Customs Organization (WCO). WCO Data Model, EORI Trader Identification & Single Window
Compendium. https://mag.wcoomd.org/uploads/2021/03/WCONEWS94.pdf,
https://www.unescap.org/sites/default/files/26%20Apr%202017%20%20Introduction%20to%20WCO%20DM.pdf, and
https://www.wcoomd.org/-/media/wco/public/global/pdf/topics/facilitation/ressources/permanenttechnical-committee/225-226/pc0555eae1a.pdf?la=es-ES
15. UNCTAD ASYCUDA. ASYCUDA Data Model & Customs Trader Interoperability.
https://asycuda.org/en/data-model/
16. European Commission. EORI Guidance Document & European Digital Identity (eIDAS 2.0 / EUDI)
Architecture Reference Framework. https://taxationcustoms.ec.europa.eu/document/download/bbe4c653-3b6d-4bed-932c-61bb77711384_en?
filename=EN_EORI%20Guidance%20document.pdf and https://eudi.dev/2.3.0/
17. United Nations Statistics Division (UNSD, 2024/2026). International Standard Industrial
Classification of All Economic Activities (ISIC), Revision 5.
https://unstats.un.org/unsd/classifications/Family/Detail/2095 and
https://unstats.un.org/unsd/classifications/Econ/Download/ISIC_Rev5_Publicationwhite_over_version.pdf
18. GLEIF / ISO 17442. Introducing the Legal Entity Identifier (LEI) & ISO 20275 ELF.
https://www.gleif.org/en/about-lei/introducing-the-legal-entity-identifier-lei
19. W3C (May 2025). Verifiable Credentials Data Model v2.0 & Bitstring Status List v1.0
Recommendations. https://www.w3.org/TR/vc-data-model-2.0/ and
https://www.w3.org/news/2025/the-verifiable-credentials-2-0-family-of-specifications-is-now-aw3c-recommendation/
20. MOSIP (Modular Open Source Identity Platform). Open-Source Foundational Digital Identity
Architecture. https://www.mosip.io/ and https://github.com/mosip
21. Digital Public Goods Alliance (DPGA). Digital Public Goods Standard.
https://www.digitalpublicgoods.net/standard
22. Southern African Development Community (SADC). SADC Member States Directory (16-State
Reference Cohort). https://www.sadc.int/member-states


