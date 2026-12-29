package e2e

import "github.com/mtjikuzu/civiclevy/internal/countrypack"

const camt054Namespace = "urn:iso:std:iso:20022:tech:xsd:camt.054.001.08"

type camt054Spec struct {
	SequenceNo int
	CreatedOn  string
	Lines      []paymentFileLine
}

func camt054Notification(pack *countrypack.Pack, spec camt054Spec) []byte {
	return camtFeedDocument(pack, camtFeedSpec{
		Namespace:     camt054Namespace,
		Container:     "BkToCstmrDbtCdtNtfctn",
		Element:       "Ntfctn",
		MessagePrefix: "EXAMPLE-CAMT054-",
		ElementPrefix: "EXAMPLE-NTF-",
		SequenceNo:    spec.SequenceNo,
		CreatedOn:     spec.CreatedOn,
		Lines:         spec.Lines,
	})
}
