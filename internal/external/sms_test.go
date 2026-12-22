package external

import (
	"os"
	"strings"
	"testing"
)

func TestLocalSMSPrivateDelivery(t *testing.T) {
	t.Parallel()
	sms := LocalSMS{Directory: t.TempDir()}
	if !sms.Send("+12345678", "synthetic") {
		t.Fatal("delivery failed")
	}
	entries, err := os.ReadDir(sms.Directory)
	if err != nil || len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".json") {
		t.Fatal(entries, err)
	}
	info, err := entries[0].Info()
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	if (LocalSMS{}).Send("+12345678", "synthetic") {
		t.Fatal("missing spool accepted")
	}
}
