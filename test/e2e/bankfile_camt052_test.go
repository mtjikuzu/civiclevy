package e2e

import "github.com/mtjikuzu/civiclevy/internal/countrypack"

const camt052Namespace = "urn:iso:std:iso:20022:tech:xsd:camt.052.001.08"

type camt052Spec struct {
	SequenceNo int
	CreatedOn  string
	Lines      []paymentFileLine
}

func camt052Intraday(pack *countrypack.Pack, spec camt052Spec) []byte {
	return camtFeedDocument(pack, camtFeedSpec{
		Namespace:     camt052Namespace,
		Container:     "BkToCstmrAcctRpt",
		Element:       "Rpt",
		MessagePrefix: "EXAMPLE-CAMT052-",
		ElementPrefix: "EXAMPLE-RPT-",
		SequenceNo:    spec.SequenceNo,
		CreatedOn:     spec.CreatedOn,
		Lines:         spec.Lines,
	})
}
