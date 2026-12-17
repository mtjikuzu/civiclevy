package countrypack

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

func guardInputs(entries ...map[string]any) []any {
	inputs := make([]any, 0, len(entries))
	for _, e := range entries {
		inputs = append(inputs, e)
	}
	return inputs
}

func guardDefs(entries ...map[string]any) []any {
	guards := make([]any, 0, len(entries))
	for _, g := range entries {
		guards = append(guards, g)
	}
	return guards
}

func inputDecl(name, typ string) map[string]any {
	return map[string]any{"name": name, "type": typ}
}

func guardDef(name, expression string) map[string]any {
	return map[string]any{"name": name, "expression": expression}
}

func setGuards(inputs, guards []any) func(map[string]any) {
	return func(m map[string]any) {
		set(m, "inputs", inputs)
		set(m, "guards", guards)
	}
}

// TestE0aNonBooleanGuardFailsLoadNamingGuard proves a guard comparing a
// boolean input to an integer fails pack load and names the guard.
func TestE0aNonBooleanGuardFailsLoadNamingGuard(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	_, err := loadMutated(t, setGuards(
		guardInputs(inputDecl("flag", "bool")),
		guardDefs(guardDef("flag_equals_one", "flag == 1")),
	))
	if err == nil {
		t.Fatal("Load pack with non-boolean guard = nil, want error")
	}
	if !strings.Contains(err.Error(), "flag_equals_one") {
		t.Fatalf("error %q does not name guard flag_equals_one", err)
	}
	if !strings.Contains(err.Error(), "Republic of Example") {
		t.Fatalf("error %q does not name the pack", err)
	}
}

// TestE0aUndeclaredGuardFieldFailsLoadNamingGuard proves a guard referencing
// an input absent from the schema fails pack load and names the guard.
func TestE0aUndeclaredGuardFieldFailsLoadNamingGuard(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	_, err := loadMutated(t, setGuards(
		guardInputs(inputDecl("flag", "bool")),
		guardDefs(guardDef("undeclared_guard", "flag && not_declared")),
	))
	if err == nil {
		t.Fatal("Load pack with undeclared guard field = nil, want error")
	}
	if !strings.Contains(err.Error(), "undeclared_guard") {
		t.Fatalf("error %q does not name guard undeclared_guard", err)
	}
}

// TestE0aGuardSyntaxErrorFailsLoadNamingGuard proves a guard expression that
// does not parse fails pack load and names the guard.
func TestE0aGuardSyntaxErrorFailsLoadNamingGuard(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	_, err := loadMutated(t, setGuards(
		guardInputs(inputDecl("flag", "bool")),
		guardDefs(guardDef("syntax_guard", "flag ==")),
	))
	if err == nil {
		t.Fatal("Load pack with syntax-error guard = nil, want error")
	}
	if !strings.Contains(err.Error(), "syntax_guard") {
		t.Fatalf("error %q does not name guard syntax_guard", err)
	}
}

// TestE0aValidPacksDifferingOnlyByGuardExpression proves two packs differing
// only in a guard expression both compile and produce different checksums.
func TestE0aValidPacksDifferingOnlyByGuardExpression(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	makePack := func(expression string) *Pack {
		pack, err := loadMutated(t, setGuards(
			guardInputs(inputDecl("flag", "bool")),
			guardDefs(guardDef("flag_guard", expression)),
		))
		if err != nil {
			t.Fatalf("Load valid pack with expression %q = %v, want nil", expression, err)
		}
		return pack
	}

	first := makePack("flag == true")
	second := makePack("flag == false")

	for name, pack := range map[string]*Pack{"first": first, "second": second} {
		if len(pack.Guards) != 1 {
			t.Fatalf("%s guards = %d, want 1", name, len(pack.Guards))
		}
		if pack.Guards[0].Checked() == nil || pack.Guards[0].Program() == nil {
			t.Fatalf("%s guard did not retain checked/compiled form", name)
		}
	}
	if first.Checksum() == second.Checksum() {
		t.Fatalf("checksums equal = %q, want different for different guard expressions", first.Checksum())
	}
}

// TestE0aPackWithoutGuardsLoadsWithStableChecksum proves a valid pack with no
// guards loads and produces a stable checksum.
func TestE0aPackWithoutGuardsLoadsWithStableChecksum(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	first, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load valid pack = %v, want nil", err)
	}
	second, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load valid pack again = %v, want nil", err)
	}
	if first.Checksum() == "" {
		t.Fatal("checksum is empty")
	}
	if first.Checksum() != second.Checksum() {
		t.Fatalf("checksums differ: %q vs %q", first.Checksum(), second.Checksum())
	}
}

// TestE0aChecksumIgnoresJSONKeyOrder proves the checksum depends on decoded
// pack content rather than the order of keys in the JSON encoding.
func TestE0aChecksumIgnoresJSONKeyOrder(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	var m map[string]json.RawMessage
	if err := json.Unmarshal(validPackBytes(t), &m); err != nil {
		t.Fatalf("decode pack: %v", err)
	}
	inputs, err := json.Marshal(guardInputs(inputDecl("flag", "bool")))
	if err != nil {
		t.Fatalf("encode inputs: %v", err)
	}
	guards, err := json.Marshal(guardDefs(guardDef("flag_guard", "flag == true")))
	if err != nil {
		t.Fatalf("encode guards: %v", err)
	}
	m["inputs"] = inputs
	m["guards"] = guards

	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	reverse := append([]string(nil), keys...)
	sort.Sort(sort.Reverse(sort.StringSlice(reverse)))

	ascending, err := Load(orderedJSON(t, m, keys), testClock())
	if err != nil {
		t.Fatalf("Load pack with ascending keys = %v, want nil", err)
	}
	descending, err := Load(orderedJSON(t, m, reverse), testClock())
	if err != nil {
		t.Fatalf("Load pack with descending keys = %v, want nil", err)
	}
	if ascending.Checksum() != descending.Checksum() {
		t.Fatalf("checksums differ for key order: %q vs %q", ascending.Checksum(), descending.Checksum())
	}
}

// TestE0aChecksumChangesWithInputSchema proves changing the declared input
// schema alone changes the checksum while both packs remain valid.
func TestE0aChecksumChangesWithInputSchema(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	withoutLimit, err := loadMutated(t, setGuards(
		guardInputs(inputDecl("flag", "bool")),
		guardDefs(guardDef("flag_guard", "flag == true")),
	))
	if err != nil {
		t.Fatalf("Load pack with one input = %v, want nil", err)
	}
	withLimit, err := loadMutated(t, setGuards(
		guardInputs(inputDecl("flag", "bool"), inputDecl("limit", "int")),
		guardDefs(guardDef("flag_guard", "flag == true")),
	))
	if err != nil {
		t.Fatalf("Load pack with two inputs = %v, want nil", err)
	}
	if withoutLimit.Checksum() == withLimit.Checksum() {
		t.Fatalf("checksums equal = %q, want different for different input schema", withLimit.Checksum())
	}
}

func orderedJSON(t *testing.T, fields map[string]json.RawMessage, keys []string) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		encodedKey, err := json.Marshal(key)
		if err != nil {
			t.Fatalf("encode key %q: %v", key, err)
		}
		buf.Write(encodedKey)
		buf.WriteByte(':')
		buf.Write(fields[key])
	}
	buf.WriteByte('}')
	return buf.Bytes()
}
