# Ledger journeys and requirement traceability (reconciled)

This is the one journey list for the ledger. It consolidates the two testing plans (JL1 to JL30 from the first, with the changes and JL31 to JL60 from the version 1.2 addendum) and aligns every journey to the final items of [the ledger roadmap](roadmap-ledger-v1.md). Journey ids are final: an item's Proves line uses them.

- **53 journeys are Release 3** (JL1 to JL52 and JL61).
- **8 journeys are Release 4, provisional** (JL53 to JL60). They are not Release 3 work and are proved only when the provisional items of section 10 are built.
- **Planned:** Release 3 journeys would run as `TestAccountingJLnn` and provisional ones as `TestPaymentsJLnn`, each end to end through the HTTP API and the event dispatcher, on the Republic of Example pack, with the simulated Payments, Audit and Enforcement senders standing in for modules that are not built.
- **Built:** no test uses those prefixes. Some journeys have end-to-end tests named `TestJLnn` in `test/e2e`, some are proved in parts by end-to-end tests of other names, and the rest are proved by package tests under `internal/accounting` and `internal/wiring`. [The journey test index](journey-test-index.md) states, journey by journey, which level is actually reached.
- The step by step scripts, fixtures and expected figures are in the two testing plans (the original ledger test plan for JL1 to JL30, the v1.2 addendum for the changes to them and for JL31 to JL60). They were written before this plan. Section 1 says how to read them.

## 1. How to read the testing plans' scripts

Six rules apply to every journey. The table after them lists each journey this plan changes.

1. **The roadmap wins on names.** The scripts use proposed routes, event names, record names and reasons, and say so. Where one differs from the roadmap (sections 3 to 5), use the roadmap's. Amounts, dates, the order of steps and the refusal cases stand unless a row below changes them. A detail of a script that the roadmap does not name is settled by the Done when checks of the items the journey lists.
2. **One journal, two views (D2).** Where a script checks a taxpayer journal and a revenue voucher as two records that commit together, check one entry through the two views. The figures are unchanged.
3. **Simulated senders (D30).** Payments, Audit and Enforcement are not built. Their facts arrive from simulated senders through the real event boundary.
4. **Refund and plan commands are Release 4 (S8).** Where a script calls a refund or plan command on the ledger, the Release 3 run delivers the matching instruction from the simulated Payments sender (roadmap section 10.1) and checks the ledger's postings. The commands, approvals and payouts are proved by JL53 to JL59.
5. **No payment order in Release 3 (S11).** Where a script checks an order receiver, a payment reference number or a receipt sent to the payer, check instead that one `liability_settlement_changed` event is published (A1o). The rest is JL60.
6. **No clearance certificate and no composed verdict (D34).** Where a script reads a clearance eligibility answer, read the balance facts the registry's gate uses (A1q).

| Journey | How this plan changes the script | Basis |
| --- | --- | --- |
| JL1 | Drop the second branch and the supplementary currency: an account is one registration, one tax type and the ledger currency. Add the race between an activation and a first posting | D9, D33. The handoff and the balance question carry no branch |
| JL2 | Rule 5 applies to the payment order steps | S11, A1o |
| JL3 | The business refusal to recover from is one the roadmap names (`reversal_target_not_posted`, as in A1x), not a missing chart mapping | A1j, A1x |
| JL6 | Channel is a field of the cleared-payment evidence. Capture by channel, the immediate receipt and payment by payment reference number are JL60. A payment that names its target is an earmarked payment | S11, A3f |
| JL7 | The return of unidentified money to its sender is not in the backlog. It needs payout details that only Payments will have | A5e |
| JL8 | A dishonour is a problem payment: reported by an officer or by the simulated sender, verified by a second officer, then reversed | A5o to A5q |
| JL9 | Retitled. Was "Keep withholding and advance credits in their year". Withholding credits are in version 1.0 only and are parked (D35). The run keeps the advance payment leg. The `DUTIES` tag waits for Filing's ad hoc return | D35, A3j |
| JL14 | An audit reassessment arrives through Filing as an amended assessment, or as an officer penalty journal. The dispute hold comes from the simulated Audit sender. Rule 6 applies | D25, D30, A4m, A5i |
| JL15 | The plan is opened and run by plan instructions from the simulated sender. The waiver is an officer journal, not an Enforcement event. Plan decisions are JL53 and JL54 | S8, A5j, A6l to A6o |
| JL16 | The reservation is asked for by the simulated Payments sender | Rule 4, A6d |
| JL17 | The run delivers the refund instructions and checks the reservation, the set-off, the payable and the paid posting | Rule 4, A6d to A6h |
| JL18 | The ledger credits refund interest for the days the instruction names. The clocks are JL57 | Rule 4, A6j |
| JL22 | No reopen request exists. The controlled variant proves that a closed month refuses entries and that a correction posts in the open period | D7 |
| JL24 | Retitled. Was "Explain tax clearance and verify the signed documents". No clearance certificate is built (D34). Only the signed statement is verified. Rule 6 applies | D34, A8q |
| JL25 | Add the UTC day boundary: the registry counts a balance as fresh by UTC day, so the run asks just before and just after midnight UTC and records the result | A1s. A pack zone other than UTC is a registry follow-up |
| JL26 | Confirming a paid refund to the registry is Release 4 (R4-1h). The Release 3 run proves the debit, zero, credit and reserved-credit answers, and that an unknown never passes | S8, A1t |
| JL27 | The competing spends are two reservation instructions, not two refund commands | Rule 4, A1v |
| JL28 | Retitled. Was "Settle in a second currency and reconcile functional amounts". One ledger currency (D33). Only the receipt is translated. The assessment and the account stay in the ledger currency | D33, A7n |
| JL29 | The reports are the arrears age report and the refund age report. Refund paid dates come from the simulated sender. Only figures those reports publish are asserted | A8r, A6p |
| JL32 | Retitled. Was "Commit both books or neither". The two books are one journal (D2), so the test is that one entry appears in both views or in neither | Rule 2 |
| JL33 | The receipt is the ledger's record of cleared-payment evidence. A receipt sent to the payer is JL60 | S11 |
| JL36 | Late-registration and underpayment penalties are raised by an officer penalty journal, not by a registry or Audit event | D25, A5i |
| JL41 | Release 3 proves the ledger side with the simulated sender. The claim, the approval and the cascade are JL55. The payout is JL56 | Rule 4 |
| JL42 | Release 3 proves the ledger side with the simulated sender. The decisions are JL53 and JL54 | Rule 4 |
| JL43 | Release 3 proves the ledger side with the simulated sender. The clocks are JL57. Tourist claims and their payout are JL58 and JL59 | Rule 4 |
| JL45 | Retitled. Was "Post private RAC vouchers and expand cash lines". Same behaviour, plain name | Rule 2 |
| JL61 | New. Neither testing plan numbered the cutover | A2h |

## 2. Release 3 journeys

| Journey | Title | What it proves | Items |
| --- | --- | --- | --- |
| JL1 | Open the correct account only once | An activation and a first posting race. One account exists per registration, tax type and currency. | A1a, A1u |
| JL2 | Post a debit, a credit and a nil version | A filed return, a refund return and a nil return each become one balanced journal. The nil one moves no balance. | A1b, A1g, A1h, A1i, A1l |
| JL3 | Recover without paying or notifying twice | Redelivery, restart and retry of a handoff give one journal and one acknowledgement. Changed content under the same reference is refused. | A1e, A1f, A1i, A1x |
| JL4 | Replace a partly paid return, then cancel and restore | An amendment nets in one journal. A cancel leaves nothing owed and a restore brings it back. Money already paid is freed and used again. | A1j, A1x, A3g |
| JL5 | Replace a deemed or provisional amount and its charges | A deemed assessment is replaced by the filed one, and its charges restate by the remainder rule. | A1j, A4j |
| JL6 | Allocate partial payments, settle an order and keep the excess | Payments clear the oldest debt first. A part payment leaves the rest owing with its due date. An overpayment waits as credit. | A1o, A3b, A3c, A3e, A3k, A3l |
| JL7 | Age and clear a suspense receipt using the original bank day | Unidentified money waits in suspense and ages. Two officers clear it to an account with its bank value day. | A3i, A5e |
| JL8 | A cleared payment bounces | A dishonoured payment reopens the debts it settled with their original due dates, and charges restate. | A4j, A5p |
| JL9 | Keep advance credits in their year | An advance payment waits as earmarked credit and meets its assessment. Withholding credits are parked. | A3j |
| JL10 | Charge lateness once on the correct dates | Late-filing and late-payment penalties post once each, from the right day, up to their caps. | A4a, A4c, A4d, A4e, A4n, A4o |
| JL11 | Run daily interest over a rate change, grace and cap | The nightly job accrues interest across a rate change, honours grace and stops at the cap. A stopped run resumes without charging twice. | A4a, A4b, A4f, A4g, A4h, A4i |
| JL12 | Correct ninety charged days across closed months | A backdated change restates charges in one entry in the open period. Closed months are untouched. | A1k, A4j |
| JL13 | Freeze one tax and still open a non-filer case | A relief hold stops charges and collection on one tax and leaves the taxpayer's other taxes running. Aged arrears still escalate once. | A4k, A4l, A8s |
| JL14 | Separate audit debt, disputed principal and a deposit | A dispute hold on a stated amount is neither charged nor collected. An earmarked deposit stays where it was sent. | A3f, A4m |
| JL15 | Honour an instalment plan, then default or waive | The ledger side of a plan: instalments settle, a default is visible, and a waiver keeps the original charge beside the credit. | A5j, A6l, A6m, A6n |
| JL16 | Carry a credit and protect a held claim | A refundable credit carries forward. A credit under refund verification cannot be refunded until it is released. | A1h, A1v, A6a, A6b |
| JL17 | Offset all collectible arrears before a single net refund | Debt on every account of the taxpayer is set off in pack order before one net residual is raised. | A6e, A6f, A6g |
| JL18 | Pay delay interest only for eligible days | Refund delay interest is credited for the days Release 4 says are eligible, and the refund age report shows it. | A6j, A6p |
| JL19 | Report impairment without erasing legal debt | The allowance and a write-off change the books and the collectable figure. The legal claim stays unless the tier extinguishes it. | A5k, A8i |
| JL20 | Make, reject, approve and correct a manual journal | Adjustment, reallocation and reversal journals pass a maker and a checker. A maker cannot approve their own journal. | A5a, A5c, A5f, A5g, A5h |
| JL21 | Reconcile Treasury cash and trace a missing sweep | Cash lines are matched to the bank statement, and a missing transfer shows as a listed difference. | A7j, A7k, A7m |
| JL22 | Seal November, correct later and control any reopening | A month closes only when the books agree, is sealed and refuses later entries. A correction goes in the open period. There is no reopen. | A8a, A8b, A8c, A8e, A8f |
| JL23 | Reproduce both the old statement and the corrected basis | A statement reads as it stood on a past day, and as corrected later. | A1m |
| JL24 | Explain the balance behind a clearance decision and verify a signed statement | The registry's gate is answered from the journal. A signed statement verifies against its bytes. No clearance certificate is issued. | A8q |
| JL25 | Give suspension and transfer the correct balance | The registry's suspension and transfer gates see the ledger's balance, an explicit zero, or a plain not known. | A1q, A1r, A1s, A1t, A2f, A6o |
| JL26 | Deregister only after business confirmation | Deregistration and succession see every account and do not pass on an unknown. | A1t |
| JL27 | Race two writers and recover the original reply | Concurrent postings, duplicate deliveries and competing reservations each end in one result. | A1e, A1v, A1w |
| JL28 | Translate a foreign currency receipt and post the exchange difference | A foreign receipt is translated at the pinned value-day rate and the difference is posted. | A7n |
| JL29 | Recompute the reported indicators from known movements | The arrears and refund age reports equal figures recomputed from the journal. | A6p, A8d, A8r, A8s |
| JL30 | Resume work after a crash and reconstruct every balance | Jobs resume from their checkpoints. Projections and chains rebuilt from lines equal what is stored. | A0m, A1c, A1w, A4i, A8c, A8f |
| JL31 | Find a posting leaf and resolve its rule | Chart search and tree. Every kind and tax type resolves to exactly one rule. A missing rule stops the posting. | A0g, A1d, A7a |
| JL32 | Commit one entry to both views or to neither | One journal is the taxpayer ledger and the revenue ledger at once. A failure leaves nothing in either. | A1b, A1d, A1o, A3l |
| JL33 | Issue six receipts and route uncertain cash | Six channels each give one receipt. A bad reference goes to suspense and never to another taxpayer. | A3b, A3f, A3i, A3k, R4-Cc, R4-Cd |
| JL34 | Clear in four tiers and stop the next sweep | The sweep clears credit in the pack's four-tier order. A second sweep posts nothing, and generated credit is never swept again. | A3c, A3d, A3h, A5f |
| JL35 | Calculate CE-01 through CE-05 at one cutoff | The five balance functions agree at one cutoff: live, as-of and rebuilt. | A1p, A1q, A4o, A6a, A8d |
| JL36 | Assess four penalty kinds and remit once | Late filing, late payment, late registration and underpayment penalties post. A waiver remits part of one, once. | A4c, A4e, A5i, A5j |
| JL37 | Send a journal back and preserve a gapless series | A send-back keeps the number, a rejected number stays used, a series has no gaps, and a taxpayer has one open journal. | A5a, A5b, A5c, A5d, A5h |
| JL38 | Write debt off the books and reinstate it lawfully | Tiers W1 to W4. No extinction unless the tier says so. Reinstatement restores the original age. | A5k, A5l |
| JL39 | Grant at most two payment extensions | Two extensions at most. The later date moves the penalty, and interest follows the pack. | A5m, A5n |
| JL40 | Attribute and resolve problem cheques | Four classes, each with a source party. A dishonour reverses and penalises. An authority's error draws no fee. | A5o, A5p, A5q, A6i, R4-Ce |
| JL41 | Reserve credit, post one NP child and release only the residual | A reservation under lock, one set-off child, a payable for the residual, then paid, failed or recalled. | A1v, A6d, A6e, A6f, A6g, A6h, A6i |
| JL42 | Post activation, service and acceleration of an approved plan | Plan booking, instalment allocation with interest recognised on payment, and termination into one accelerated debt. | A6l, A6m, A6n, A6o |
| JL43 | Book authorised delay interest and tourist refunds | Delay interest and a tourist refund reach the ledger, balanced in both views. | A6j, A6k |
| JL44 | Deliver an interim and a consolidated statement | An interim statement per account and a consolidated one per taxpayer, issued and delivered with a digest. | A1m, A8o, A8p, A8q |
| JL45 | Post private ledger vouchers and expand cash lines | Transfer, receipt and payment vouchers, drafts private to their maker, debits first, cash journals and late bank references. | A7b, A7e, A7f |
| JL46 | Follow twelve months from GL to source | Opening, movement and closing by month, drilled down to the source entry. | A7c, A7d |
| JL47 | Ingest three ISO 20022 feeds and CSV once | Statements, notifications and CSV load once and in sequence, with gaps visible. | A7g, A7h, A7i |
| JL48 | Match four streams and approve the weekly bank reconciliation | Automatic and manual matching. The reconciliation statement is approved and locks. The four streams agree or the difference is listed. | A7j, A7k, A7l, A7m |
| JL49 | Close the fiscal year in guarded stages | Pre-close, adjustments, closing entries and lock. Revenue starts the new year at zero. | A8b, A8g, A8h |
| JL50 | Reconstruct the three IPSAS statements | Performance, position and cash flow tie to the trial balance and to cash. | A8j, A8k, A8l |
| JL51 | Revise a budget with a traceable approval | A budget is captured, approved and revised by version. | A8m |
| JL52 | Explain a budget variance using cash evidence | Actuals against the approved budget, by month and by year. | A8n |
| JL61 | Cut over from the simulation with a handoff in flight | New in this plan. The import keeps every journal reference, a handoff in flight is answered once, and going back is refused. | A2a, A2b, A2c, A2d, A2e, A2g, A2h |

## 3. Release 4 journeys (provisional, incomplete)

**Not Release 3 work.** These wait for the Release 4 plan. The items named are the provisional items of section 10 of the roadmap.

| Journey | Title | What it proves | Items |
| --- | --- | --- | --- |
| JL53 | Simulate both plan methods, approve and complete | Provisional. Annuity and equal-principal schedules, approval, the down payment and completion. | R4-2a, R4-2c, R4-2d, R4-2e, R4-2f, R4-2j |
| JL54 | Review a missed instalment and accelerate once | Provisional. Default after grace, termination by two officers, one acceleration, and the notices. | R4-2g, R4-2h, R4-2i |
| JL55 | Carry small credits and complete the mandatory set-off cascade | Provisional. A refund claim, the floor below which credit carries forward, approval and the set-off. | R4-1a, R4-1b, R4-1c, R4-1i |
| JL56 | Send one net pain.001 and reconcile its outcome | Provisional. One net payout instruction, its outcome, and the confirmation to the registry. | R4-1d, R4-1e, R4-1h |
| JL57 | Start, pause and stop the refund clocks | Provisional. The refund clock, verification, and the days that earn delay interest. | R4-1f, R4-1g |
| JL58 | Capture tourist VAT claims at a desk and by agent CSV | Provisional. Tourist claims captured one by one and in bulk. | R4-3a, R4-3b |
| JL59 | Inspect high-value goods and settle each tourist rail | Provisional. Risk controls, inspection and payout by each mode. | R4-3c, R4-3d |
| JL60 | Match a payment order and notify the correct owners | Provisional. Payment orders, payment reference numbers, cleared payments by channel and receipts to the payer. | R4-Cb, R4-Cc, R4-Cd, R4-Ce, R4-Cf |

## 4. Items that prove no journey by themselves

These are groundwork, contracts, pack sections and pure functions. Their Done when checks are their proof, and the journeys of the items that depend on them exercise them.

A0a, A0b, A0c, A0d, A0e, A0f, A0h, A0i, A0j, A0k, A0l, A0n, A1n, A3a, A6c, R4-0a, R4-2b, R4-Ca.

## 5. Scoring

The testing plans' rubric stands unchanged: four grades scored 95, 85, 65 and 35, defined in the version 1.2 testing plan. Every journey weighs 3 except JL29, which weighs 2. JL61 is added with weight 3. Release 3 therefore has 53 journeys with a total weight of 158, and the provisional section has 8 journeys with a weight of 24. Both the plain mean and the weighted mean of Release 3 must reach 90.

## 6. Requirement traceability

Every requirement of PRD version 1.2, the items that implement it and the journeys that prove it. "Release 3, completed in Release 4" means the ledger side is built in Release 3 and the decision or workflow is a provisional Release 4 item.

| ACC | Requirement | Release 3 items | Release 4 items (provisional) | Journeys | Where | Note |
| --- | --- | --- | --- | --- | --- | --- |
| ACC-001 | Taxpayer account provisioning | A0k, A0l, A1a, A1u | none | JL1 | Release 3 | Also opens at first posting (D9) |
| ACC-002 | Append-only ledger store | A1b, A1c, A1w, A8e, A8f | none | JL2, JL22, JL27, JL30, JL32 | Release 3 | Chain per account (D11) |
| ACC-003 | Balanced double entry | A0j, A1b, A1d, A1w | none | JL2, JL27, JL30, JL31, JL32 | Release 3 | Integer minor units (D4) |
| ACC-004 | Effective and posting dates | A1d, A1k, A4b, A8a | none | JL11, JL12, JL22, JL31, JL32 | Release 3 | D6, D7 |
| ACC-005 | Idempotent event ingestion | A0f, A0i, A1e, A1f, A1g, A1h, A1i, A1n, A1o, A1w, A2a, A2c, A2d, A3a, A3b, A3l, A6c | none | JL2, JL3, JL6, JL16, JL27, JL30, JL32, JL33, JL61 | Release 3 | Key is source, kind and business reference (ADR 0004) |
| ACC-006 | Liability component tagging | A0g, A1b, A1g, A3j, A6l | none | JL2, JL9, JL15, JL31, JL32, JL42 | Release 3 | `DUTIES` parked with Filing's ad hoc duty returns |
| ACC-007 | Multi-currency translation | A7n | none | JL28 | Release 3 | Foreign receipts only (D33) |
| ACC-008 | Period-end balance snapshots | A0m, A6p, A7c, A8c, A8d, A8r, A8s | none | JL13, JL18, JL22, JL29, JL30, JL35, JL46 | Release 3 | Never read for clearance (D21) |
| ACC-009 | Multi-channel receipt capture | A1o, A3a, A3b, A3f, A3j, A3k | R4-Ca, R4-Cb, R4-Cc, R4-Cd | JL6, JL9, JL14, JL32, JL33, JL60 (provisional) | Release 3, completed in Release 4 | Ledger side only. Capture is Release 4 (S11). A thin version is the optional slice of section 10.4 |
| ACC-010 | Configurable waterfall | A3c, A3d, A3e, A3f, A6m | none | JL6, JL14, JL15, JL33, JL34, JL42 | Release 3 | Typed pack table |
| ACC-011 | Unallocated receipts in suspense | A3i, A5e | none | JL7, JL33 | Release 3 |  |
| ACC-012 | Four-tier automatic reconciliation | A3c, A3d, A3h | none | JL6, JL34 | Release 3 |  |
| ACC-013 | Prevent repeated reallocation | A3h, A5f | none | JL20, JL34 | Release 3 |  |
| ACC-014 | Partial clearing and remaining principal | A3c, A3e, A3g | none | JL4, JL6, JL34 | Release 3 |  |
| ACC-015 | Statutory interest | A4a, A4b, A4f, A4g, A4h, A4i, A4j, A6j | none | JL5, JL8, JL10, JL11, JL12, JL18, JL30, JL43 | Release 3 |  |
| ACC-016 | Automated penalty posting | A4a, A4c, A4d, A4e, A4i, A4n, A5i | none | JL10, JL11, JL30, JL36 | Release 3 |  |
| ACC-017 | Interest and penalty suspension | A4k, A4l, A4m, A5n, A6b, A6o | R4-1f | JL13, JL14, JL16, JL25, JL39, JL42, JL57 (provisional) | Release 3, completed in Release 4 | Relief holds added from the built contract |
| ACC-018 | Waivers and remissions | A5j | none | JL15, JL36 | Release 3 |  |
| ACC-019 | Calculation entities CE-01 to CE-07 | A0j, A1p, A3c, A4c, A4f, A4g, A6a, A6e | R4-2a | JL6, JL10, JL11, JL16, JL17, JL34, JL35, JL36, JL41, JL53 (provisional) | Release 3, completed in Release 4 | CE-06 and CE-07 belong to plans |
| ACC-020 | Refundable net credit calculation | A1h, A1v, A6a | none | JL2, JL16, JL27, JL35, JL41 | Release 3 |  |
| ACC-021 | Seven journal categories | A5a, A5f, A5g, A5h, A5i, A5j, A5k, A6f | R4-1b | JL15, JL17, JL19, JL20, JL34, JL36, JL37, JL38, JL41, JL55 (provisional) | Release 3, completed in Release 4 | The refund category is Release 4 |
| ACC-022 | Voucher numbering | A5b | none | JL37 | Release 3 |  |
| ACC-023 | One open journal per taxpayer | A1v, A5d, A6d | none | JL16, JL27, JL37, JL41 | Release 3 |  |
| ACC-024 | Maker-checker approval and send-back | A0h, A5a, A5c | R4-1b, R4-2d | JL20, JL37, JL53 (provisional), JL55 (provisional) | Release 3, completed in Release 4 |  |
| ACC-025 | Reversal pairs | A0i, A1j, A1w, A3g, A5h, A5p, A6f, A6i, A6n | none | JL4, JL5, JL8, JL15, JL17, JL20, JL27, JL30, JL37, JL40, JL41, JL42 | Release 3 |  |
| ACC-026 | Write-off tiers and non-extinction | A5k | none | JL19, JL38 | Release 3 |  |
| ACC-027 | Write-back and reinstatement | A5l | none | JL38 | Release 3 |  |
| ACC-028 | Plan eligibility and floor | none | R4-2b, R4-2c, R4-2d, R4-2e | JL53 (provisional) | Release 4 | Release 4 |
| ACC-029 | Dual amortisation methods | none | R4-2a, R4-2b | JL53 (provisional) | Release 4 | Release 4 |
| ACC-030 | Plan activation accounting | A6l, A6m | R4-2e, R4-2f | JL15, JL42, JL53 (provisional) | Release 3, completed in Release 4 | Posting in Release 3, decision in Release 4 |
| ACC-031 | Automated default detection | A6o | R4-2b, R4-2g, R4-2j | JL25, JL42, JL53 (provisional), JL54 (provisional) | Release 3, completed in Release 4 | Facts in Release 3, watching in Release 4 |
| ACC-032 | Plan termination and acceleration | A6n | R4-2h, R4-2j | JL15, JL42, JL53 (provisional), JL54 (provisional) | Release 3, completed in Release 4 |  |
| ACC-033 | Statutory plan notices | none | R4-2i | JL54 (provisional) | Release 4 | Release 4 |
| ACC-034 | Bounded due-date extensions | A1k, A5m | none | JL12, JL39 | Release 3 | Payment extension, distinct from Filing's (D29) |
| ACC-035 | Effect of payment extensions on accrual | A5n | none | JL39 | Release 3 |  |
| ACC-036 | Problem cheque lifecycle | A5o, A5q, A6i | R4-1e, R4-Ce | JL40, JL41, JL56 (provisional), JL60 (provisional) | Release 3, completed in Release 4 | The cheque register itself is Release 4, not yet planned |
| ACC-037 | Dishonour reversal and penalty | A4j, A5p, A5q | none | JL5, JL8, JL12, JL40 | Release 3 |  |
| ACC-038 | Refund eligibility and de minimis | A6d | R4-1a | JL41, JL55 (provisional) | Release 3, completed in Release 4 | Release 4, with the reservation in Release 3 |
| ACC-039 | Mandatory cross-tax set-off | A6e, A6f | R4-1c | JL17, JL41, JL55 (provisional) | Release 3, completed in Release 4 | The set-off is Release 3 |
| ACC-040 | Net residual disbursement | A6g, A6h, A6i | R4-1d, R4-1e, R4-1h, R4-3d | JL17, JL40, JL41, JL56 (provisional), JL59 (provisional) | Release 3, completed in Release 4 | Rails not yet planned |
| ACC-041 | Refund processing time and delay interest | A6j, A6p | R4-1g | JL18, JL29, JL43, JL57 (provisional) | Release 3, completed in Release 4 | The posting and the age report are Release 3. The clock is Release 4 |
| ACC-042 | Tourist refund capture | none | R4-3a, R4-3b | JL58 (provisional) | Release 4 | Release 4 |
| ACC-043 | Tourist refund risk controls | none | R4-3c | JL59 (provisional) | Release 4 | Release 4 |
| ACC-044 | Tourist refund posting to the general ledger | A6k | R4-3d | JL43, JL59 (provisional) | Release 3, completed in Release 4 |  |
| ACC-045 | Interim and consolidated statements | A1m, A8o | none | JL23, JL44 | Release 3 |  |
| ACC-046 | Statement delivery and verifiable proof | A8p, A8q | none | JL24, JL44 | Release 3 |  |
| ACC-047 | Running balance API | A0h, A0k, A1l, A1p, A1q, A3k, A4o, A6a | R4-1i | JL2, JL6, JL10, JL16, JL25, JL33, JL35, JL55 (provisional) | Release 3, completed in Release 4 |  |
| ACC-048 | Nine-level chart of accounts | A0g, A1a, A7a | none | JL1, JL31 | Release 3 | Pack content (D36) |
| ACC-049 | Declarative posting rules | A0g, A0i, A1d | none | JL31, JL32 | Release 3 |  |
| ACC-050 | Revenue journal vouchers | A5a, A7b | none | JL20, JL37, JL45 | Release 3 |  |
| ACC-051 | General and subsidiary ledger inquiries | A7c, A7d | none | JL46 | Release 3 |  |
| ACC-052 | Cash journals | A7e, A7f | none | JL45 | Release 3 | Bank reference as a separate row, not an edit |
| ACC-053 | Bank statement ingestion | A7g, A7h, A7i | none | JL47 | Release 3 |  |
| ACC-054 | Automatic and manual bank reconciliation | A7j, A7k, A7l, A7m | none | JL21, JL48 | Release 3 |  |
| ACC-055 | Guided fiscal year-end close | A8a, A8b, A8e, A8g, A8h | none | JL22, JL49 | Release 3 | Month seal kept (D38) |
| ACC-056 | Financial statements | A8i, A8j, A8k, A8l | none | JL19, JL50 | Release 3 |  |
| ACC-057 | Revenue budget lifecycle | A8m | none | JL51 | Release 3 |  |
| ACC-058 | Budget versus actuals | A8n | none | JL52 | Release 3 |  |

58 requirements. 38 are implemented by Release 3 items alone. 15 are started in Release 3 and completed by provisional Release 4 items. 5 are Release 4 only. None is left without an item. What is parked inside a requirement is named in its note and in [roadmap section 14](roadmap-ledger-v1.md#14-not-in-this-backlog).

**Parked, with the reason**

| What | Requirement | Reason | What would bring it in |
| --- | --- | --- | --- |
| Withholding credits | v1.0 only | Version 1.2 does not require them and no document names their source | A named source and a contract |
| The `DUTIES` liability type | ACC-006 | Filing parked ad hoc duty returns (FIL-028) | Filing's ad hoc return |
| Automatic late-registration penalty | ACC-016 | The registry publishes no late-registration fact. An officer journal covers it | A registry event |
| Automatic underpayment penalty | ACC-016 | Audit is not built. An officer journal covers it | An Audit contract |
| Foreign-currency taxpayer accounts | ACC-007 | One ledger currency. Only receipts are translated | A pack with a second currency |
| Receipt capture and payment reference numbers | ACC-009 | Release 4 (S11). Optional thin slice in section 10.4, not scheduled | The Release 4 plan |
| A tax clearance certificate | none in version 1.2 | Dropped by version 1.2 | A named issuer |
| Scale figures as CI gates | Non-functional targets | Rehearsal targets (S10) | The rehearsal plan |
