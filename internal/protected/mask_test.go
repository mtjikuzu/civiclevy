package protected

import (
	"encoding/json"
	"testing"
)

func TestMaskNestedChangesAndShortValues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ path, value, want string }{
		{"family_name", "de Silva", "d. S."},
		{"given_names", "Éva Lynn", "Éva L."},
		{"name", "", ""},
		{"phone", "1234", "****"},
		{"email", "éva@example.test", "é***@example.test"},
		{"email", "bad", "***"},
		{"email", "", ""},
		{"document_number", "123456789", "*****6789"},
		{"company_number", "000000012", "*****0012"},
		{"bank_reference", "£12345", "**2345"},
		{"trading_names/1", "One Two", "One T."},
		{"language", "en", "en"},
	} {
		if got := MaskField(tc.path, tc.value); got != tc.want {
			t.Errorf("%s got %q want %q", tc.path, got, tc.want)
		}
	}
	v, err := MaskChange("/profile/branches", []byte(`[{"contact":{"phone":"123456"},"opening":1.20,"name":"The Shop"}]`))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(v)
	if err != nil || string(data) != `[{"contact":{"phone":"**3456"},"name":"The S.","opening":1.20}]` {
		t.Fatalf("masked change %s %v", data, err)
	}
	if _, err := MaskChange("/profile", []byte("{")); err == nil {
		t.Fatal("invalid change accepted")
	}
}
