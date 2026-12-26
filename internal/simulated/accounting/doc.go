// Package accounting is the simulated Accounting receiver. It uses the Accounting
// schema and publishes to the outbox source urn:civiclevy:accounting.
//
// The receiver applies one Filing liability handoff's entries together in an
// append-only journal keyed by source, kind and business reference. An
// identical retry returns the original acknowledgement, changed content under
// the same reference is refused, and a reversal is accepted once and only
// against a posted entry.
//
// Tests drive its behaviour through a fixture directory named by
// CIVICLEVY_ACCOUNTING_DIR: a file named "unavailable" makes the receiver fail
// every delivery attempt, and "refuse.json" maps a business reference (or "*")
// to the reason returned in a refusal event.
package accounting
