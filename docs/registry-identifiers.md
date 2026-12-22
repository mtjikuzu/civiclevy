# Registry message identifiers and duplicate rules

Resolve names within the operation before comparing business keys. An empty
alias supplies no value. Reject contradictory nonempty aliases. Keep references
opaque and case sensitive. A delivery attempt, correlation ID, timestamp or
field spelling never distinguishes two business operations.

| Canonical field | Where legacy values come from |
| --- | --- |
| `taxpayer_reference` | `taxpayer` on outbound requests and legacy events. Filing registration starts and year-end changes also use `target` for the taxpayer. An untyped legacy target suffices there. A typed taxpayer target must agree with the required taxpayer field. |
| `registration_reference` | `registration` on Filing instructions and credential messages, also `task_payload.registration` on clearance tasks. Reinstatement targets the registration. |
| `case_reference` | `case_ref` on task notices and legacy case messages, also `task_payload.case_reference` on routed tasks. Task and deregistration targets identify the case. |
| `request_reference` | `amendment` for profile decisions and follow-ups including year-end changes. On a registration start the request is the application. On a status notice it is the status request. |
| `task_payload.action` | `task_action` on flat notices with `case_ref` and `task_deadline`, and on escalations. The task notice row stores this as `action`. Outer event `action` describes routing or escalation. |

Keep `target` scoped to its operation. A profile certificate replacement
targets an outbound request, compulsory approval targets its request and
succession targets a purchase. Generic lifecycle events target their subject.
Never infer a taxpayer from those values or from the recipient.

## Business keys

Each row scopes its key to the operation. A repeat retains the first queued
instruction, notice or event. Changing a key component creates independent
work. The outbox enforces the derived event ID and the outbound queue enforces
request key and source plus kind. An ordered stream can contain many keys.

| Operation | Key components and replay behaviour |
| --- | --- |
| Clearance task including refund clearance | Case, retry key, destination, task action. Both producers use the same length-prefixed encoding. Carry the resulting `idempotency_key` on every copy. The receiver applies once per destination and task event ID derived from that key, even across transport IDs. Order by case. |
| Task escalation | One escalation per task idempotency key, separate from routing. |
| Deregistration debit statement or payment notice | Case, notice kind, tax type and optional basis reference. The type also distinguishes outbox subjects. Each type gets one of each kind. Collection and enforcement tasks include the type in their retry keys. |
| Other owner notices including amendment decisions and return notices | Request, kind and optional reference such as the return obligation. |
| Suspension case notices | Case, kind and optional reference. |
| Deregistration closure notice or certificate | Case, kind and effective date. |
| Filing resumption or reinstatement certificate replacement | Registration, action and effective date. Each action has its own event. |
| Filing registration start | Registration and effective date. |
| Compulsory registration notice | Approval request. |
| Profile year-end, sector transfer and certificate requests | Amendment and request kind. Transfer-triggered replacement uses transfer and kind. The profile replacement event reuses the request key. |
| Filing year-end event | Amendment, previous and new year ends, taxpayer revision. Order by taxpayer. |
| Succession debt alert | One per purchase across all tax types. |
| Lifecycle transitions including credential triggers | Subject, revision, sequence, action, previous and next state. Each append allocates a step. Replay the committed event ID to redeliver a step. |

Receiver acknowledgements for an already applied event do not repeat the
effect. Stored historical envelopes retain their original IDs and fields.

## Payload compatibility

New producers write `schema_id` and integer `schema_version` together. The
identifier names the [AsyncAPI component](../api/asyncapi.yaml) at the root
of the message or inside CloudEvents `data`. Version 1 keeps existing
business keys, ordering, field names and meanings. CloudEvents `specversion`
and the catalogue release number evolve independently.

Readers ignore additional optional fields. Adding one is compatible only if
an old reader can ignore it and a new reader can process its absence with
identical effects. Require a new version for removals, renames, type, format,
unit or meaning changes, new required fields, changed defaults, wider closed
enums or changed identity and ordering rules. Deploy readers before writers
and keep the old reader for retained messages and retries. Never change a
stored message to upgrade it.

Validate the original before grant projection and before acknowledging a
duplicate. A projection can omit fields outside the grant. Report an
unsupported version as `unknown-version` and a wrong component, incomplete
marker or invalid version 1 body as `malformed-payload`. Delivery records
failed attempts without committing the effect or consuming its dedup key.

### Legacy variants

The following unmarked messages retain their original fields. Resolve the
aliases above for the operation. Nested records inherit the containing
schema. An older routed task is the sole version-only exception.

| Schema ID | Historical shape and discriminator |
| --- | --- |
| `TransitionData` | Registry CloudEvents use target, revision, action, previous and next states and changed fields. The catalogue groups registration, identity, owner, profile, routing, review, representation, status, suspension, closure, escalation and credential events by type. Notice template fields are a local rendering context derived from the event. |
| `TransitionData` for Filing | Registration starts carry registration, taxpayer, type and start day. Resumptions carry registration, type and effective day. Year-end changes carry amendment, taxpayer, both year ends and taxpayer revision, optionally the transitional period. |
| `TransitionData` for tasks | Both clearance and refund events already carried version 1, task ID, destination, idempotency and ordering keys. Read the flat case/action/deadline aliases or nested task payload. New copies include the schema ID and nested payload. |
| `TaskNotice` | Local task row with case_ref, destination, action, key, deadline and acknowledgement and escalation states. |
| `Request` | Amendment or transfer plus kind, destination and request key. Year-end and sector changes carry the old and new values. Certificate replacement carries changed fields. Queue JSON stores the markers with those values. The request exposes them on its root. |
| `Pause` | Filing pause by case, registration, taxpayer and tax type. |
| `FinalPeriod` | Truncate by case, taxpayer and effective day with due interval and period targets. Older monthly targets supply cancelled_from instead of original_period_end. |
| `Restore` | Restore by case, taxpayer and effective day with captured schedule targets and optional reason. |
| `StubPeriod` | Year-end event ID, amendment, taxpayer, revision, old and new year ends and optional transitional period. |
| `FilingRegistrationInstruction` | Local start receipt with event ID, registration, taxpayer, tax type and effective day, optionally application, cadence, fiscal start and TIN. |
| `RefundRequest` | Accounting reference, case, registration, taxpayer, tax type, amount, currency and state with optional confirmation time. |
