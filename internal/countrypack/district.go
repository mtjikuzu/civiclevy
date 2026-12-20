package countrypack

import (
	"math"
)

// Point is a geographic coordinate used for district catchment polygons.
type Point struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

// Polygon is an ordered closed ring of points. The ring is implicitly closed
// from the last point back to the first; callers do not repeat the first point.
type Polygon []Point

// District is one configured catchment district mapped to a serving office.
type District struct {
	Code    string  `json:"code"`
	Office  string  `json:"office"`
	Polygon Polygon `json:"polygon"`
}

// valid reports whether p carries finite coordinates within geographic range.
func (p Point) valid() bool {
	if math.IsNaN(p.Latitude) || math.IsNaN(p.Longitude) ||
		math.IsInf(p.Latitude, 0) || math.IsInf(p.Longitude, 0) {
		return false
	}
	return p.Latitude >= -90 && p.Latitude <= 90 && p.Longitude >= -180 && p.Longitude <= 180
}

// ContainsPoint reports whether point lies inside or on the boundary of the
// polygon. Boundary points (on an edge or vertex) are inside: the check first
// tests edge membership, then applies a ray-casting inside test for interior
// points. A polygon with fewer than three points contains no point.
func (poly Polygon) ContainsPoint(point Point) bool {
	if len(poly) < 3 {
		return false
	}
	for i := range poly {
		if pointOnSegment(point, poly[i], poly[(i+1)%len(poly)]) {
			return true
		}
	}
	inside := false
	for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
		pi, pj := poly[i], poly[j]
		intersects := (pi.Latitude > point.Latitude) != (pj.Latitude > point.Latitude)
		if !intersects {
			continue
		}
		crossingLongitude := (pj.Longitude-pi.Longitude)*(point.Latitude-pi.Latitude)/(pj.Latitude-pi.Latitude) + pi.Longitude
		if point.Longitude < crossingLongitude {
			inside = !inside
		}
	}
	return inside
}

// pointOnSegment reports whether point lies on the closed segment a-b using a
// small tolerance for floating-point arithmetic.
func pointOnSegment(point, a, b Point) bool {
	const epsilon = 1e-9
	cross := (point.Latitude-a.Latitude)*(b.Longitude-a.Longitude) -
		(point.Longitude-a.Longitude)*(b.Latitude-a.Latitude)
	if math.Abs(cross) > epsilon {
		return false
	}
	minLat, maxLat := math.Min(a.Latitude, b.Latitude)-epsilon, math.Max(a.Latitude, b.Latitude)+epsilon
	minLon, maxLon := math.Min(a.Longitude, b.Longitude)-epsilon, math.Max(a.Longitude, b.Longitude)+epsilon
	return point.Latitude >= minLat && point.Latitude <= maxLat &&
		point.Longitude >= minLon && point.Longitude <= maxLon
}

// DistrictForOffice returns the configured district serving office, if any.
// The second result is false when no district maps to the office.
func (p *Pack) DistrictForOffice(office string) (District, bool) {
	if p == nil || office == "" {
		return District{}, false
	}
	for _, district := range p.Districts {
		if district.Office == office {
			return district, true
		}
	}
	return District{}, false
}

// DistrictForPoint returns the first configured district whose polygon
// contains point. The second result is false when no polygon contains it.
func (p *Pack) DistrictForPoint(point Point) (District, bool) {
	if p == nil {
		return District{}, false
	}
	for _, district := range p.Districts {
		if district.Polygon.ContainsPoint(point) {
			return district, true
		}
	}
	return District{}, false
}

// checkDistricts validates every configured district polygon and its office
// reference. A pack without districts remains valid for countries that do not
// configure catchment geometry.
func (p *Pack) checkDistricts() error {
	seenCode := map[string]bool{}
	seenOffice := map[string]bool{}
	for _, district := range p.Districts {
		if err := p.checkDistrictIdentity(district, seenCode, seenOffice); err != nil {
			return err
		}
		if err := checkDistrictPolygon(district.Polygon); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) checkDistrictIdentity(district District, seenCode, seenOffice map[string]bool) error {
	if district.Code == "" {
		return invalid("districts", "missing code")
	}
	if seenCode[district.Code] {
		return invalid("districts", "duplicate code")
	}
	seenCode[district.Code] = true
	if district.Office == "" {
		return invalid("districts", "missing office")
	}
	if seenOffice[district.Office] {
		return invalid("districts", "duplicate office")
	}
	seenOffice[district.Office] = true
	if !p.hasOfficeCode(district.Office) {
		return invalid("districts", unknownOfficeReason)
	}
	return nil
}

func checkDistrictPolygon(polygon Polygon) error {
	if len(polygon) < 3 {
		return invalid("districts", "polygon needs at least three points")
	}
	for _, point := range polygon {
		if !point.valid() {
			return invalid("districts", "invalid polygon coordinate")
		}
	}
	return nil
}

func (p *Pack) hasOfficeCode(code string) bool {
	for _, office := range p.Offices {
		if office.Code == code {
			return true
		}
	}
	return false
}
