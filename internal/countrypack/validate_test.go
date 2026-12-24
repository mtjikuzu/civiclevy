package countrypack

import (
	"slices"
	"strings"
	"testing"
)

type validationCase struct {
	name     string
	setting  string
	notValue string
	mutate   func(m map[string]any)
}

// TestValidationRules proves one broken copy per validation rule is rejected
// and names the setting without exposing the broken value.
func TestValidationRules(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	cases := []validationCase{
		{name: "missing edition", setting: "edition", mutate: func(m map[string]any) {
			set(m, "edition", "")
		}},
		{name: "unrecognised edition", setting: "edition", notValue: "bad edition!", mutate: func(m map[string]any) {
			set(m, "edition", "bad edition!")
		}},
		{name: "invalid validFrom", setting: "validFrom", mutate: func(m map[string]any) {
			set(m, "validFrom", "not-a-date")
		}},
		{name: "validUntil before validFrom", setting: "validUntil", mutate: func(m map[string]any) {
			set(m, "validUntil", "2025-01-01")
		}},
		{name: "unsupported calendar", setting: "calendar", mutate: func(m map[string]any) {
			set(m, "calendar", "julian")
		}},
		{name: "unsupported timezone", setting: "timezone", mutate: func(m map[string]any) {
			set(m, "timezone", "Not/AZone")
		}},
		{name: "missing timezone", setting: "timezone", mutate: func(m map[string]any) {
			set(m, "timezone", "")
		}},
		{name: "missing currency", setting: "currency", mutate: func(m map[string]any) {
			set(m, "currency", "")
		}},
		{name: "unsupported fractional digits", setting: "fractionalDigits", mutate: func(m map[string]any) {
			set(m, "fractionalDigits", 10)
		}},
		{name: "unsupported rounding", setting: "rounding", mutate: func(m map[string]any) {
			set(m, "rounding", "floor")
		}},
		{name: "missing languages", setting: "languages", mutate: func(m map[string]any) {
			set(m, "languages", []any{})
		}},
		{name: "duplicate language", setting: "languages", mutate: func(m map[string]any) {
			set(m, "languages", append(arr(m, "languages"), map[string]any{"code": "en", "label": "Dup"}))
		}},
		{name: "missing default language", setting: "defaultLanguage", mutate: func(m map[string]any) {
			set(m, "defaultLanguage", "")
		}},
		{name: "duplicate office", setting: "offices", mutate: func(m map[string]any) {
			set(m, "offices", append(arr(m, "offices"), map[string]any{"code": "A", "name": "Dup"}))
		}},
		{name: "duplicate role", setting: "roles", mutate: func(m map[string]any) {
			set(m, "roles", append(arr(m, "roles"), map[string]any{"code": "applicant", "label": "Dup"}))
		}},
		{name: "invalid activity code", setting: "sectors", notValue: "46", mutate: func(m map[string]any) {
			first := arr(m, "sectors")[0].(map[string]any)
			set(first, "code", "46")
		}},
		{name: "duplicate legal form", setting: "legalForms", mutate: func(m map[string]any) {
			set(m, "legalForms", append(arr(m, "legalForms"), map[string]any{"code": "company", "label": "Dup", "iso20275": "", "issuers": []any{"HOME"}}))
		}},
		{name: "duplicate jurisdiction", setting: "jurisdictions", mutate: func(m map[string]any) {
			set(m, "jurisdictions", append(arr(m, "jurisdictions"), map[string]any{"code": "HOME", "name": "Dup", "countryCode": "", "subdivisions": []any{}}))
		}},
		{name: "duplicate document kind", setting: "identity.documentKinds", mutate: func(m map[string]any) {
			identity := obj(m, "identity")
			set(identity, "documentKinds", append(arr(identity, "documentKinds"), map[string]any{
				"code": "card", "label": "Dup",
				"format":  map[string]any{"segments": []any{map[string]any{"kind": "digits", "length": 9}}},
				"issuers": []any{"HOME"}, "requiresExpiry": false,
			}))
		}},
		{name: "missing refund policy", setting: "taxes.refundTypes", mutate: func(m map[string]any) {
			delete(obj(m, "taxes"), "refundTypes")
		}},
		{name: "unknown refund type", setting: "taxes.refundTypes", mutate: func(m map[string]any) {
			set(obj(m, "taxes"), "refundTypes", []string{"unknown"})
		}},
		{name: "duplicate refund type", setting: "taxes.refundTypes", mutate: func(m map[string]any) {
			set(obj(m, "taxes"), "refundTypes", []string{"vat", "vat"})
		}},
		{name: "duplicate tax type", setting: "taxes.types", mutate: func(m map[string]any) {
			taxes := obj(m, "taxes")
			set(taxes, "types", append(arr(taxes, "types"), map[string]any{"code": "vat", "label": "Dup"}))
		}},
		{name: "duplicate mandate kind", setting: "mandates.kinds", mutate: func(m map[string]any) {
			mandates := obj(m, "mandates")
			set(mandates, "kinds", append(arr(mandates, "kinds"), map[string]any{
				"code": "tax_practitioner", "label": "Dup", "actions": []any{"read_profile"},
				"licenceFormat": "PR-######", "organisationOnly": false, "representativeIndividual": false,
				"maxAcceptedPerClient": 1,
			}))
		}},
		{name: "duplicate grant instrument", setting: "grants", mutate: func(m map[string]any) {
			set(m, "grants", append(arr(m, "grants"), map[string]any{"instrument": "Example 1"}))
		}},
		{name: "missing document kinds", setting: "identity.documentKinds", mutate: func(m map[string]any) {
			set(obj(m, "identity"), "documentKinds", []any{})
		}},
		{name: "missing tax types", setting: "taxes.types", mutate: func(m map[string]any) {
			set(obj(m, "taxes"), "types", []any{})
		}},
		{name: "legal form unknown issuer", setting: "country mapping", notValue: "ZZ", mutate: func(m map[string]any) {
			first := arr(m, "legalForms")[0].(map[string]any)
			set(first, "issuers", []any{"ZZ"})
		}},
		{name: "address format unknown country", setting: "country mapping", notValue: "ZZ", mutate: func(m map[string]any) {
			af := obj(m, "addressFormats")
			af["ZZ"] = af["HOME"]
		}},
		{name: "routing default unknown office", setting: "routing.default", mutate: func(m map[string]any) {
			set(obj(m, "routing"), "default", "Z")
		}},
		{name: "routing homeSouth unknown office", setting: "routing.homeSouth", mutate: func(m map[string]any) {
			set(obj(m, "routing"), "homeSouth", "Z")
		}},
		{name: "mandate kind unknown action", setting: "mandates.kinds", notValue: "decide", mutate: func(m map[string]any) {
			mandates := obj(m, "mandates")
			kind := arr(mandates, "kinds")[0].(map[string]any)
			set(kind, "actions", append(arr(kind, "actions"), "decide"))
		}},
		{name: "public lookup without consultation permission", setting: "publicLookup.basis", mutate: func(m map[string]any) {
			for _, item := range arr(m, "grants") {
				g := item.(map[string]any)
				if g["purpose"] == "TIN validity" {
					set(g, "fields", slices.DeleteFunc(arr(g, "fields"), func(field any) bool { return field == "consultation_reference" }))
				}
			}
		}},
		{name: "public lookup unknown basis", setting: "publicLookup.basis", mutate: func(m map[string]any) {
			set(obj(m, "publicLookup"), "basis", "Example 99")
		}},
		{name: "evidence token impossible range", setting: "identity.evidenceToken", mutate: func(m map[string]any) {
			token := obj(obj(m, "identity"), "evidenceToken")
			set(token, "minLength", 32)
			set(token, "maxLength", 8)
		}},
		{name: "company number inconsistent format", setting: "identity.companyNumber", mutate: func(m map[string]any) {
			cn := obj(obj(m, "identity"), "companyNumber")
			set(cn, "segments", []any{map[string]any{"kind": "letters", "length": 8}})
		}},
		{name: "bank token inconsistent format", setting: "identity.bankToken", mutate: func(m map[string]any) {
			bt := obj(obj(m, "identity"), "bankToken")
			set(bt, "segments", []any{map[string]any{"kind": "letters", "length": 12}})
		}},
		{name: "document kind empty format", setting: "identity.documentKinds", mutate: func(m map[string]any) {
			identity := obj(m, "identity")
			kind := arr(identity, "documentKinds")[0].(map[string]any)
			set(obj(kind, "format"), "segments", []any{})
		}},
		{name: "document kind overlapping spaces", setting: "identity.documentKinds", mutate: func(m map[string]any) {
			identity := obj(m, "identity")
			set(identity, "documentKinds", append(arr(identity, "documentKinds"), map[string]any{
				"code": "secondary_card", "label": "Secondary card",
				"format":  map[string]any{"segments": []any{map[string]any{"kind": "digits", "length": 9}}},
				"issuers": []any{"HOME"}, "requiresExpiry": false,
			}))
		}},
		{name: "tin serial digits zero", setting: "tin.serialDigits", mutate: func(m map[string]any) {
			set(obj(m, "tin"), "serialDigits", 0)
		}},
		{name: "tin min serial below one", setting: "tin", mutate: func(m map[string]any) {
			set(obj(m, "tin"), "minSerial", 0)
		}},
		{name: "tin max below min", setting: "tin", mutate: func(m map[string]any) {
			tin := obj(m, "tin")
			set(tin, "maxSerial", 5)
			set(tin, "minSerial", 10)
		}},
		{name: "unknown check algorithm", setting: "tin.algorithm", mutate: func(m map[string]any) {
			set(obj(m, "tin"), "algorithm", "crc32")
		}},
		{name: "weights for weightless algorithm", setting: "tin.weights", mutate: func(m map[string]any) {
			set(obj(m, "tin"), "algorithm", "luhn")
		}},
		{name: "nonpositive weight", setting: "tin.weights", mutate: func(m map[string]any) {
			tin := obj(m, "tin")
			weights := arr(tin, "weights")
			weights[0] = 0
			set(tin, "weights", weights)
		}},
		{name: "checksum misses substitution", setting: "tin.weights", notValue: "11", mutate: func(m map[string]any) {
			tin := obj(m, "tin")
			weights := arr(tin, "weights")
			weights[0] = 11
			set(tin, "weights", weights)
		}},
		{name: "tin serial range exceeds width", setting: "tin", mutate: func(m map[string]any) {
			set(obj(m, "tin"), "maxSerial", 100000000)
		}},
		{name: "ownership threshold out of range", setting: "controllingPersons.thresholdPercent", mutate: func(m map[string]any) {
			set(obj(m, "controllingPersons"), "thresholdPercent", 150)
		}},
		{name: "unknown controlling basis", setting: "controllingPersons.bases", mutate: func(m map[string]any) {
			set(obj(m, "controllingPersons"), "bases", []any{"control"})
		}},
		{name: "nonpositive client cap", setting: "mandates.maxAcceptedPerRepresentative", mutate: func(m map[string]any) {
			set(obj(m, "mandates"), "maxAcceptedPerRepresentative", 0)
		}},
		{name: "nonpositive per-kind client cap", setting: "mandates.kinds", mutate: func(m map[string]any) {
			kind := arr(obj(m, "mandates"), "kinds")[0].(map[string]any)
			set(kind, "maxAcceptedPerClient", 0)
		}},
		{name: "missing per-kind client cap", setting: "mandates.kinds", mutate: func(m map[string]any) {
			kind := arr(obj(m, "mandates"), "kinds")[0].(map[string]any)
			delete(kind, "maxAcceptedPerClient")
		}},
		{name: "mandate max valid days", setting: "mandates.maxValidDays", mutate: func(m map[string]any) {
			set(obj(m, "mandates"), "maxValidDays", 0)
		}},
		{name: "nonpositive rate limit", setting: "publicLookup", mutate: func(m map[string]any) {
			set(obj(m, "publicLookup"), "perClientPerMinute", 0)
		}},
		{name: "phone impossible range", setting: "contact.phone", mutate: func(m map[string]any) {
			phone := obj(obj(m, "contact"), "phone")
			set(phone, "minDigits", 15)
			set(phone, "maxDigits", 8)
		}},
		{name: "phone missing prefix", setting: "contact.phone", mutate: func(m map[string]any) {
			set(obj(obj(m, "contact"), "phone"), "prefix", "")
		}},
		{name: "pass numeric prefix overlaps TIN space", setting: "pass.prefix", mutate: func(m map[string]any) { set(obj(m, "pass"), "prefix", "1") }},
		{name: "pass exceeds transactional counter", setting: "pass", mutate: func(m map[string]any) { set(obj(m, "pass"), "serialDigits", 19) }},
		{name: "pass impossible range", setting: "pass", mutate: func(m map[string]any) {
			set(obj(m, "pass"), "validDays", 0)
		}},
		{name: "statistics freshness", setting: "scheduling.statisticsMaxAgeMinutes", mutate: func(m map[string]any) {
			set(obj(m, "scheduling"), "statisticsMaxAgeMinutes", 0)
		}},
		{name: "scheduling dormancy", setting: "scheduling.dormancyDays", mutate: func(m map[string]any) {
			set(obj(m, "scheduling"), "dormancyDays", 0)
		}},
		{name: "scheduling invalid time", setting: "scheduling.dailyRunAt", mutate: func(m map[string]any) {
			set(obj(m, "scheduling"), "dailyRunAt", "25:00")
		}},
		{name: "taxes horizon", setting: "taxes.startHorizonDays", mutate: func(m map[string]any) {
			set(obj(m, "taxes"), "startHorizonDays", 0)
		}},
		{name: "vat rate", setting: "taxes.vat.rate", mutate: func(m map[string]any) {
			set(obj(obj(m, "taxes"), "vat"), "rate", 0)
		}},
		{name: "vat due day", setting: "taxes.vat.dueDay", mutate: func(m map[string]any) {
			set(obj(obj(m, "taxes"), "vat"), "dueDay", 0)
		}},
		{name: "vat missing edition", setting: "taxes.vat.edition", mutate: func(m map[string]any) {
			set(obj(obj(m, "taxes"), "vat"), "edition", "")
		}},
		{name: "capture days", setting: "processing.captureDays", mutate: func(m map[string]any) {
			set(obj(m, "processing"), "captureDays", 0)
		}},
		{name: "digital deadline overflow", setting: "processing.digitalVatDeadlineHours", mutate: func(m map[string]any) {
			set(obj(m, "processing"), "digitalVatDeadlineHours", 3000000)
		}},
		{name: "VAT missing from digital catalogue", setting: "taxes.types", mutate: func(m map[string]any) {
			taxes := obj(m, "taxes")
			types := arr(taxes, "types")
			set(taxes, "types", append(types[:1], types[2:]...))
		}},
		{name: "processing deadline", setting: "processing.digitalVatDeadlineHours", mutate: func(m map[string]any) {
			set(obj(m, "processing"), "digitalVatDeadlineHours", 0)
		}},
		{name: "company entry deadline", setting: "checks", mutate: func(m map[string]any) {
			set(obj(m, "checks"), "companyEntrySeconds", 4)
		}},
		{name: "checks range", setting: "checks", mutate: func(m map[string]any) {
			set(obj(m, "checks"), "timeoutSeconds", 0)
		}},
		{name: "checks retry count", setting: "checks.retryDelaySeconds", mutate: func(m map[string]any) {
			set(obj(m, "checks"), "retryDelaySeconds", []any{60})
		}},
		{name: "checks retry delay nonpositive", setting: "checks.retryDelaySeconds", mutate: func(m map[string]any) {
			set(obj(m, "checks"), "retryDelaySeconds", []any{60, 0})
		}},
		{name: "risk range", setting: "risk", mutate: func(m map[string]any) {
			set(obj(m, "risk"), "newImporterWindowDays", 0)
		}},
		{name: "risk refund threshold", setting: "risk.refundFlagThreshold", mutate: func(m map[string]any) {
			set(obj(m, "risk"), "refundFlagThreshold", "abc")
		}},
		{name: "delivery range", setting: "delivery", mutate: func(m map[string]any) {
			set(obj(m, "delivery"), "repeatDelaySeconds", 0)
		}},
		{name: "delivery retry delay nonpositive", setting: "delivery.retryDelaySeconds", mutate: func(m map[string]any) {
			set(obj(m, "delivery"), "retryDelaySeconds", []any{60, 0})
		}},
		{name: "size unknown level", setting: "sizes.turnover", mutate: func(m map[string]any) {
			turnover := arr(obj(m, "sizes"), "turnover")
			set(turnover[0].(map[string]any), "level", "huge")
		}},
		{name: "size importer minimum", setting: "sizes.importerMinimum", mutate: func(m map[string]any) {
			set(obj(m, "sizes"), "importerMinimum", "huge")
		}},
		{name: "size sector minimum", setting: "sizes.sector4690Minimum", mutate: func(m map[string]any) {
			set(obj(m, "sizes"), "sector4690Minimum", "huge")
		}},
		{name: "service group threshold", setting: "serviceGroups.hnwiAssetThreshold", mutate: func(m map[string]any) {
			set(obj(m, "serviceGroups"), "hnwiAssetThreshold", "abc")
		}},
		{name: "vat voluntary threshold", setting: "taxes.vat.voluntaryFrom", mutate: func(m map[string]any) {
			set(obj(obj(m, "taxes"), "vat"), "voluntaryFrom", "abc")
		}},
		{name: "vat direct threshold", setting: "taxes.vat.directFrom", mutate: func(m map[string]any) {
			set(obj(obj(m, "taxes"), "vat"), "directFrom", "abc")
		}},
		{name: "vat unordered thresholds", setting: "taxes.vat", mutate: func(m map[string]any) {
			set(obj(obj(m, "taxes"), "vat"), "voluntaryFrom", "600000.00")
		}},
		{name: "grant missing recipient", setting: "grants", mutate: func(m map[string]any) {
			set(arr(m, "grants")[0].(map[string]any), "recipient", "")
		}},
		{name: "grant missing purpose", setting: "grants", mutate: func(m map[string]any) {
			set(arr(m, "grants")[0].(map[string]any), "purpose", "")
		}},
		{name: "grant invalid date", setting: "grants", mutate: func(m map[string]any) {
			set(arr(m, "grants")[0].(map[string]any), "validFrom", "bad")
		}},
		{name: "grant missing fields", setting: "grants", mutate: func(m map[string]any) {
			set(arr(m, "grants")[0].(map[string]any), "fields", []any{})
		}},
		{name: "grant unrecognised field", setting: "grants", notValue: "secret_field", mutate: func(m map[string]any) {
			grant := arr(m, "grants")[0].(map[string]any)
			set(grant, "fields", append(arr(grant, "fields"), "secret_field"))
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_ = t.Context()
			_, err := loadMutated(t, tc.mutate)
			if err == nil {
				t.Fatalf("load = nil, want error naming %q", tc.setting)
			}
			if !strings.Contains(err.Error(), tc.setting) {
				t.Fatalf("error %q does not name setting %q", err, tc.setting)
			}
			if tc.notValue != "" && strings.Contains(err.Error(), tc.notValue) {
				t.Fatalf("error %q exposes value %q", err, tc.notValue)
			}
		})
	}
}

func TestValidityRequiresPublicDisclosureFields(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		for _, raw := range arr(m, "grants") {
			g, _ := raw.(map[string]any)
			if g["recipient"] == "public" {
				g["fields"] = []string{"active_indication"}
			}
		}
	})
	if err == nil {
		t.Fatal("incomplete public grant accepted")
	}
}
