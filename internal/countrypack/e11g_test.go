package countrypack

import "testing"

func TestInvalidQualityCapRejected(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) { set(m, "qualityRecordCap", 0) })
	assertNamedFailure(t, err, "qualityRecordCap", "")
}
