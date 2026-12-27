package countrypack

// CIProbeValue exists only to measure CI time after a change to a package that
// many others import. It is reverted before merge.
func CIProbeValue(n int) int {
	return n*3 + 1
}
