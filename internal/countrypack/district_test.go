package countrypack

import "testing"

func TestDistrictPolygonContainment(t *testing.T) {
	t.Parallel()
	square := Polygon{{Latitude: 0, Longitude: 0}, {Latitude: 0, Longitude: 10}, {Latitude: 10, Longitude: 10}, {Latitude: 10, Longitude: 0}}
	cases := []struct {
		name  string
		point Point
		want  bool
	}{
		{"inside", Point{Latitude: 5, Longitude: 5}, true},
		{"edge", Point{Latitude: 0, Longitude: 5}, true},
		{"vertex", Point{Latitude: 10, Longitude: 10}, true},
		{"outside", Point{Latitude: 50, Longitude: 50}, false},
		{"outside collinear", Point{Latitude: 0, Longitude: 15}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := square.ContainsPoint(tc.point); got != tc.want {
				t.Fatalf("ContainsPoint(%+v) = %v, want %v", tc.point, got, tc.want)
			}
		})
	}
	if (Polygon{{Latitude: 0, Longitude: 0}, {Latitude: 1, Longitude: 1}}).ContainsPoint(Point{Latitude: 0, Longitude: 0}) {
		t.Fatal("degenerate polygon contained a point")
	}
	concave := Polygon{{Latitude: 0, Longitude: 0}, {Latitude: 0, Longitude: 10}, {Latitude: 5, Longitude: 5}, {Latitude: 10, Longitude: 10}, {Latitude: 10, Longitude: 0}}
	if concave.ContainsPoint(Point{Latitude: 8, Longitude: 9}) {
		t.Fatal("concave polygon contained a point outside its notch")
	}
	if !concave.ContainsPoint(Point{Latitude: 2, Longitude: 5}) {
		t.Fatal("concave polygon did not contain an interior point")
	}
}

func TestDistrictPackLookups(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default pack: %v", err)
	}
	if district, ok := pack.DistrictForOffice("B"); !ok || district.Code != "DIST-B" {
		t.Fatalf("DistrictForOffice(B) = %+v %v", district, ok)
	}
	if _, ok := pack.DistrictForOffice("Z"); ok {
		t.Fatal("DistrictForOffice(Z) unexpectedly found")
	}
	if _, ok := (*Pack)(nil).DistrictForOffice("B"); ok {
		t.Fatal("nil pack found district")
	}
	if district, ok := pack.DistrictForPoint(Point{Latitude: 5, Longitude: 5}); !ok || district.Office != "B" {
		t.Fatalf("DistrictForPoint inside B = %+v %v", district, ok)
	}
	if _, ok := pack.DistrictForPoint(Point{Latitude: 50, Longitude: 50}); ok {
		t.Fatal("DistrictForPoint outside all polygons unexpectedly found")
	}
	if _, ok := (*Pack)(nil).DistrictForPoint(Point{}); ok {
		t.Fatal("nil pack found district for point")
	}
}

func TestDistrictValidation(t *testing.T) {
	t.Parallel()
	valid := func() *Pack {
		pack, err := Default(testClock())
		if err != nil {
			t.Fatalf("Default pack: %v", err)
		}
		return pack
	}
	mutations := []struct {
		name string
		mut  func(*Pack)
	}{
		{"missing code", func(p *Pack) { p.Districts[0].Code = "" }},
		{"duplicate code", func(p *Pack) { p.Districts[1].Code = p.Districts[0].Code }},
		{"missing office", func(p *Pack) { p.Districts[0].Office = "" }},
		{"duplicate office", func(p *Pack) { p.Districts[1].Office = p.Districts[0].Office }},
		{"unknown office", func(p *Pack) { p.Districts[0].Office = "Z" }},
		{"short polygon", func(p *Pack) { p.Districts[0].Polygon = p.Districts[0].Polygon[:2] }},
		{"invalid coordinate", func(p *Pack) { p.Districts[0].Polygon[0].Latitude = 91 }},
	}
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pack := valid()
			tc.mut(pack)
			if err := pack.checkDistricts(); err == nil {
				t.Fatal("checkDistricts = nil, want error")
			}
		})
	}
	if err := valid().checkDistricts(); err != nil {
		t.Fatalf("valid districts rejected: %v", err)
	}
}
