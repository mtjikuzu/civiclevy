package external

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"
	"time"
)

func TestLocalCompanyRequiresMatchingVerifiedSnapshot(t *testing.T) {
	t.Parallel()
	const record = `{"company_number":"00001234","verified":true,"legal_name":"Example Ltd","incorporation_date":"2020-01-01","status":"active","directors":["Ada Example"]}`
	files := fstest.MapFS{
		"00001234.json": {Data: []byte(record)},
		"12345678.json": {Data: []byte(record)},
		"00000000.json": {Data: []byte("{")},
	}
	for _, number := range []string{"00001234", "12345678", "00000000"} {
		receiver := LocalCompany{Files: files, Today: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
		err := receiver.Receive(t.Context(), "test", map[string]string{"company_number": number})
		if err != nil || (receiver.Facts != nil) != (number == "00001234") {
			t.Fatalf("number %s facts %+v error %v", number, receiver.Facts, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	receiver := LocalCompany{Files: files}
	if err := receiver.Receive(ctx, "cancelled", map[string]string{"company_number": "00001234"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
