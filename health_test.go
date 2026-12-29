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
	if got := lockstep(ps, day(20, func(int) float64 { return 1.002 })); len(got) != 0 {
		t.Errorf("following the exchange rate: %v", got)
	}

	// Archived prices from a sale, against the first live ones.
	archived := func(n int, live string) []Obs {
		var out []Obs
		for i, o := range obs {
			if o.Src, o.Date = "cc", "2025-11-28"; i < n {
				o.Price *= .4
			}
			out = append(out, o)
		}
		for _, o := range obs {
			o.Date = live
			out = append(out, o)
		}
		return append(out, Obs{Date: "2026-01-10", ID: "elsewhere", Price: 1})
	}
	if got := lockstep(ps, archived(8, "2026-01-08")); len(got) != 1 || !strings.Contains(got[0], "s: 8 of 20 products with an archived price are now about +150%") {
		t.Errorf("an old sale: %v", got)
	}
	if got := lockstep(ps, archived(7, "2026-01-08")); len(got) != 0 {
		t.Errorf("a few on sale long ago: %v", got)
	}
	if got := lockstep(ps, archived(20, "2026-01-01")); len(got) != 0 {
		t.Errorf("said more than a week ago: %v", got)
	}
}

func TestMarketHealth(t *testing.T) {
	cfg := &Config{
		Market:      "fishing-na",
		Name:        "Fishing",
		Region:      Region{Name: "North America", Countries: map[string]string{"US": "USD", "CA": "CAD"}},
		MinProducts: 2,
		MinShops:    2,
		Categories:  []Category{{Name: "Rods"}, {Name: "Reels"}},
	}
	st := &Store{
		Shops: []*Shop{
			{Host: "a.com", Country: "US", Status: "active"},
			{Host: "b.com", Country: "US", Status: "active"},
			{Host: "c.com", Country: "US", Status: "refused", Refusals: 3},
			{Host: "d.ca", Country: "CA", Status: "active"},
			{Host: "dry.ca", Country: "CA", Status: "active"},
		},
		Products: []*Product{
			{Host: "a.com", Path: "/1", Country: "US", Category: "Rods", Variants: []Variant{{GTIN: "123"}}},
			{Host: "b.com", Path: "/2", Country: "US", Category: "Rods", Variants: []Variant{{MPN: "X1"}}},
			{Host: "a.com", Path: "/3", Country: "US", Category: "Reels", Variants: []Variant{{}}},
			{Host: "a.com", Path: "/4", Country: "US", Category: "Reels", Variants: []Variant{{}}},
			{Host: "b.com", Path: "/5", Country: "US", Category: "Reels", Variants: []Variant{{}}},              // sold out
			{Host: "b.com", Path: "/5u", Country: "US", Category: "Reels", Variants: []Variant{{Cond: "used"}}}, // used stays out
			{Host: "d.ca", Path: "/6", Country: "CA", Category: "Rods", Variants: []Variant{{Gone: true, GTIN: "999"}}},
			{Host: "d.ca", Path: "/7", Country: "CA", Category: "excluded", Variants: []Variant{{GTIN: "888"}}},
		},
	}
	obs := []Obs{
		{Date: "2026-01-01", ID: "a.com/1#", Price: 10},
		{Date: "2026-01-01", ID: "b.com/2#", Price: 10},
		{Date: "2026-01-01", ID: "a.com/3#", Price: 10},
		{Date: "2026-01-01", ID: "a.com/4#", Price: 10},
		{Date: "2026-01-01", ID: "b.com/5#", Price: 10, Out: true},
		{Date: "2026-01-01", ID: "b.com/5u#", Price: 10},
		{Date: "2026-01-01", ID: "d.ca/6#", Price: 10},
	}
	series := []Series{
		{Region: "ALL", Category: "Rods", Points: []Point{{Date: "2026-01-01", Value: 100}}},
		{Region: "US", Category: "Rods", Points: []Point{{Date: "2026-01-01", Value: 100}}},
	}
	h := marketHealth(cfg, st, obs, series, "2026-01-01")
	if h.Live != 1 || h.Total != 2 || h.CodedPct != 29 {
		t.Errorf("market summary: %+v", h)
	}
	if len(h.Countries) != 2 || h.Countries[0].Country != "CA" || h.Countries[1].Country != "US" {
		t.Fatalf("countries: %+v", h.Countries)
	}
	ca, us := h.Countries[0], h.Countries[1]
	if ca.Active != 1 || ca.Dry != 1 || ca.Refused != 0 || ca.Products != 1 || ca.Live != 0 {
		t.Errorf("CA: %+v", ca)
	}
	if us.Active != 2 || us.Refused != 1 || us.Dry != 0 || us.Products != 4 || us.Live != 1 {
		t.Errorf("US: %+v", us)
	}
	md := formatHealth([]MarketHealth{h}, "2026-01-01")
	if !strings.Contains(md, "Region lines: **1/2** live") ||
		!strings.Contains(md, "Country lines: **1/4** live (**1** waiting on shops, **2** on products)") ||
		!strings.Contains(md, "US Reels (2p/1s), CA Rods (1p/1s)") {
		t.Errorf("unexpected markdown:\n%s", md)
	}
}
