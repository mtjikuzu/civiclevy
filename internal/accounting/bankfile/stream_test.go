package bankfile

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestParseStreamDeliversHeaderAndLines(t *testing.T) {
	t.Parallel()
	var headers []Statement
	var references []string
	_, err := ParseStream(strings.NewReader(validCSV), 2, StreamSink{
		Header: func(header Statement) error {
			headers = append(headers, header)
			return nil
		},
		Line: func(line Line) error {
			references = append(references, line.EntryReference)
			return nil
		},
	})
	if err != nil || len(headers) != 1 || headers[0].SequenceNo != 12 ||
		len(references) != 2 || references[0] != "E-001" || references[1] != "E-002" {
		t.Fatalf("stream = headers %+v, references %v, %v", headers, references, err)
	}
	got, err := ParseStream(bytes.NewReader(readCamtFixture(t, "republic_of_example_statement_1.xml")), 2, StreamSink{})
	if err != nil || got.SequenceNo != 1 || got.ClosingBalance != 205000 {
		t.Fatalf("XML stream without callbacks = %+v, %v", got, err)
	}
}

func TestParseStreamReturnsSinkErrors(t *testing.T) {
	t.Parallel()
	stop := errors.New("sink stopped")
	_, err := ParseStream(strings.NewReader(validCSV), 2, StreamSink{
		Line: func(Line) error { return stop },
	})
	if !errors.Is(err, stop) {
		t.Fatalf("line sink error = %v, want %v", err, stop)
	}
	_, err = ParseStream(strings.NewReader(validCSV), 2, StreamSink{
		Header: func(Statement) error { return stop },
	})
	if !errors.Is(err, stop) {
		t.Fatalf("header sink error = %v, want %v", err, stop)
	}
	_, err = ParseStream(bytes.NewReader(readCamtFixture(t, "republic_of_example_statement_1.xml")), 2, StreamSink{
		Line: func(Line) error { return stop },
	})
	if !errors.Is(err, stop) {
		t.Fatalf("XML line sink error = %v, want %v", err, stop)
	}
}
