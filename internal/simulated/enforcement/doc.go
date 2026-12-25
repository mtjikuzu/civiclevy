// Package enforcement is the simulated Enforcement receiver and relief hold
// source. It owns schema enforcement and its own outbox source
// urn:civiclevy:enforcement.
//
// The receiver records each non-filer case request once per request reference.
// Tests drive relief holds by calling PlaceHold and LiftHold on a Receiver;
// each call appends a version 1 hold event to enforcement.outbox for the
// shared dispatcher to deliver.
package enforcement
