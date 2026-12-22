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
		Subtype:           profileString(profile.Subtype),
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

// segmentationProfileFields lists the profile fields that feed the size and
// service-group rules. Address and contact changes do not trigger a new
// segmentation decision.
var segmentationProfileFields = []string{
	"subtype",
	"economic_activity",
	"primary_sector",
	"annual_turnover",
	"employee_count",
	"import_intent",
	"export_intent",
	"declared_net_assets",
	"informal_activity",
}

// SegmentationInputsChanged reports whether an approved amendment changed any
// profile field that segmentation evaluates.
func SegmentationInputsChanged(oldProfile, newProfile Profile) bool {
	oldFields := profileFieldMap(oldProfile)
	newFields := profileFieldMap(newProfile)
	for _, field := range segmentationProfileFields {
		if string(oldFields[field]) != string(newFields[field]) {
			return true
		}
	}
	return false
}
