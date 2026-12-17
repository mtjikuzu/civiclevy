package party

import "github.com/mtjikuzu/civiclevy/internal/countrypack"

// SegmentationFacts maps a profile snapshot onto the section 4 segmentation
// inputs, reusing the R7a TaxChoiceFacts contract instead of duplicating those
// inputs. It never carries identity or candidate data. kind comes from the
// application or party record; temporary marks a light-path party awaiting
// conversion.
func SegmentationFacts(kind string, profile Profile, temporary bool) countrypack.SegmentationFacts {
	sector := ""
	if profile.PrimarySector != nil {
		sector = *profile.PrimarySector
	}
	assets := ""
	if profile.DeclaredNetAssets != nil {
		assets = profile.DeclaredNetAssets.String()
	}
	return countrypack.SegmentationFacts{
		TaxChoiceFacts:    TaxChoiceFacts(profile, "", false, false),
		Kind:              kind,
		PrimarySector:     sector,
		DeclaredNetAssets: assets,
		InformalActivity:  profileFlag(profile.InformalActivity),
		Temporary:         temporary,
	}
}

// EvaluateSegmentation classifies a profile snapshot with the pack's ordered
// size thresholds, trade floors and service-group precedence.
func EvaluateSegmentation(kind string, profile Profile, pack *countrypack.Pack, temporary bool) countrypack.SegmentationDecision {
	return pack.EvaluateSegmentation(SegmentationFacts(kind, profile, temporary))
}
