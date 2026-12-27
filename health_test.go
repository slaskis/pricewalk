package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestReplay(t *testing.T) {
	cfg, ps := indexFixture()
	o := func(d, p string, v float64) Obs {
		return Obs{Date: "2026-01-" + d, ID: "s" + p + "#", Price: v, Currency: "USD"}
	}
	check := func(obs []Obs) []string {
		now, _ := buildIndex(cfg, ps, obs, "2026-01-02")
		return replay(cfg, ps, obs, now, "2026-01-02")
	}
	calm := []Obs{o("01", "/a", 10), o("01", "/b", 10), o("02", "/a", 11)}
	if got := check(calm); len(got) != 0 {
		t.Errorf("a price that already counts: %v", got)
	}
	held := []Obs{o("01", "/a", 10), o("01", "/b", 10), o("02", "/a", 40)}
	if got := check(held); len(got) == 0 || !strings.Contains(got[0], "100.00 would become 200.00") {
		t.Errorf("a jump that waits: %v", got)
	}
	if len(held) != 3 {
		t.Error("the prices themselves must not change")
	}
}

func TestLockstep(t *testing.T) {
	var ps []*Product
	var obs []Obs
	for i := range 20 {
		p := &Product{Host: "s", Path: fmt.Sprint("/", i), Category: "Rods", Variants: []Variant{{}}}
		ps = append(ps, p)
		obs = append(obs, Obs{Date: "2026-01-01", ID: p.VID(p.Variants[0]), Price: 100 + float64(i)})
	}
	day := func(n int, ratio func(int) float64) []Obs {
		out := append([]Obs{}, obs...)
		for _, o := range obs[:n] {
			o.Date, o.Price = "2026-01-02", o.Price*ratio(int(o.Price))
			out = append(out, o)
		}
		return out
	}
	vat := func(int) float64 { return .8 }
	if got := lockstep(ps, day(12, vat)); len(got) != 1 || !strings.Contains(got[0], "s: 12 of 20 products moved by about -20%") {
		t.Errorf("VAT left out: %v", got)
	}
	if got := lockstep(ps, day(7, vat)); len(got) != 0 {
		t.Errorf("a few on sale: %v", got)
	}
	if got := lockstep(ps, day(20, func(i int) float64 { return 1 + float64(i-90)/100 })); len(got) != 0 {
		t.Errorf("each its own way: %v", got)
	}
}
