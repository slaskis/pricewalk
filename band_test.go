package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestBandAndDrift(t *testing.T) {
	cfg, _ := indexFixture()
	var ps []*Product
	add := func(host string, i int) string {
		p := &Product{Host: host, Path: fmt.Sprint("/", i), Category: "Rods", Country: "US", Variants: []Variant{{}}}
		ps = append(ps, p)
		return p.VID(p.Variants[0])
	}
	o := func(date, id string, v float64) Obs { return Obs{Date: date, ID: id, Price: v, Currency: "USD"} }
	var same, split, drift []Obs
	for i := range 20 {
		a, b := add("a", i), add("b", i)
		same = append(same, o("2026-01-01", a, 10), o("2026-01-01", b, 10), o("2026-01-02", a, 11), o("2026-01-02", b, 11))
		split = append(split, o("2026-01-01", a, 10), o("2026-01-01", b, 10), o("2026-01-02", a, 12))
		// Shop a has a sale in February. Shop b joins before it ends.
		drift = append(drift, o("2026-01-01", a, 10), o("2026-02-01", a, 5), o("2026-02-02", b, 10), o("2026-03-01", a, 10), o("2026-03-01", b, 10))
	}
	run := func(obs []Obs, today string) (Point, float64) {
		slices.SortStableFunc(obs, func(x, y Obs) int { return strings.Compare(x.Date, y.Date) })
		s, _ := buildIndex(cfg, ps, obs, today)
		for _, x := range s {
			if x.Region == "US" && x.Category == "Rods" {
				return x.Points[len(x.Points)-1], x.Fitted
			}
		}
		return Point{}, 0
	}
	if p, _ := run(same, "2026-01-02"); p.Value != 110 || p.Low != 0 {
		t.Errorf("all agree, so no band: %+v", p)
	}
	// Two shops that disagree say little, however many products they have.
	if p, _ := run(split, "2026-01-02"); p.Value != 109.54 || p.Low > 103 || p.High < 116 {
		t.Errorf("two shops: %+v", p)
	}
	if p, fit := run(drift, "2026-03-01"); p.Value > 75 || fit < 80 {
		t.Errorf("chained %v should drift, fitted %v far less", p.Value, fit)
	}
}
