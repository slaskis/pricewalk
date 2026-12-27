package main

import (
	"math"
	"slices"
	"sort"
)

// A vatStep is a rate in percent from a date on.
type vatStep struct {
	From string
	Pct  float64
}

// vatRates holds the VAT a shop charges consumers, by country and kind of goods.
// The empty kind is the standard rate, which also covers kinds not listed.
// Countries that aren't here show prices before tax. Sources: Your Europe (EU
// rates), gesetze-im-internet.de UStG Anlage 2 (coffee 12, prepared feed 37),
// Belastingdienst, Skatteetaten, Skatteverket, and HMRC VFOOD7720 and notice
// 701/15. When a rate changes, add a step and leave the old one.
var vatRates = map[string]map[string][]vatStep{
	"DE": {"": {{"", 19}}, "food": {{"", 7}}, "petfood": {{"", 7}}},
	"DK": {"": {{"", 25}}},
	"GB": {"": {{"", 20}}, "food": {{"", 0}}}, // food here means what we follow: coffee
	"NL": {"": {{"", 21}}, "food": {{"", 9}}},
	"NO": {"": {{"", 25}}, "food": {{"", 15}}},
	"SE": {"": {{"", 25}}, "food": {{"", 12}, {"2026-04-01", 6}, {"2028-01-01", 12}}},
}

func vatSteps(country, kind string) []vatStep {
	if s := vatRates[country][kind]; s != nil {
		return s
	}
	return vatRates[country][""]
}

func vatRate(country, kind, date string) float64 {
	pct := 0.0
	for _, s := range vatSteps(country, kind) {
		if s.From <= date {
			pct = s.Pct
		}
	}
	return pct
}

// vatKind is the kind of goods a category holds, for goods with their own rate.
func (c *Config) vatKind(category string) string {
	for _, k := range c.Categories {
		if k.Name == category {
			return k.VAT
		}
	}
	return ""
}

func (s *Store) netShops() map[string]bool {
	net := map[string]bool{}
	for _, x := range s.Shops {
		if x.Net {
			net[x.Host] = true
		}
	}
	return net
}

// tax fills in what a price is with and without tax. Files keep what the shop
// showed; this is only done to copies, when publishing or comparing.
//
// Shops where VAT is 25% can mix the two: dyrebutikk.no gives 247.20 for one page
// that says 309, and 669 for another that says 669. Their prices are whole kroner
// with VAT, so there a whole price has it already.
func (o Obs) tax(rate float64, shopShowsNet bool) Obs {
	if rate == 25 && o.Price == math.Trunc(o.Price) {
		shopShowsNet = false
	}
	o.Tax, o.Calc = rate, shopShowsNet && rate > 0
	if shopShowsNet {
		o.Net, o.Price = o.Price, math.Round(o.Price*(100+rate))/100
	} else {
		o.Net = o.Price / (1 + rate/100)
	}
	return o
}

// withTax returns the prices with tax worked out at the rate of their day. Where
// a rate changed between two prices it repeats the price on that day, so that
// the change shows up when it happened.
func (s *Store) withTax(cfg *Config, obs []Obs, today string) []Obs {
	type about struct{ country, kind string }
	of := map[string]about{}
	for _, p := range s.Products {
		for _, v := range p.Variants {
			of[p.VID(v)] = about{p.Country, cfg.vatKind(p.Category)}
		}
	}
	net := s.netShops()
	host := map[string]bool{}
	for _, p := range s.Products {
		for _, v := range p.Variants {
			host[p.VID(v)] = net[p.Host]
		}
	}
	prev := map[string]Obs{}
	var out []Obs
	add := func(o Obs, until string) { // repeats o at every change up to a date
		a := of[o.ID]
		carry := liveCarry
		if o.Src != "" {
			carry = histCarry
		}
		for _, step := range vatSteps(a.country, a.kind) {
			if o.Date < step.From && step.From < until && daysSince(o.Date, step.From) <= carry {
				r := o
				r.Date, r.made = step.From, true
				out = append(out, r.tax(step.Pct, host[o.ID]))
			}
		}
	}
	for _, o := range obs {
		if p, ok := prev[o.ID]; ok {
			add(p, o.Date)
		}
		prev[o.ID] = o
		a := of[o.ID]
		out = append(out, o.tax(vatRate(a.country, a.kind, o.Date), host[o.ID]))
	}
	for _, o := range prev {
		add(o, today+"~") // today included
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// untaxed is the same list with prices without tax.
func untaxed(obs []Obs) []Obs {
	out := slices.Clone(obs)
	for i := range out {
		out[i].Price = out[i].Net
	}
	return out
}

// markNetShops finds shops whose pages carry prices without VAT. They give
// themselves away: 832.50 is an odd price, but with 20% VAT it is 999. Not at
// 25%, where 20% off looks just the same: 159.20 is 199 without VAT, or on sale.
// There a person has to look at a page, and set "net" in shops.json.
func (a *App) markNetShops() {
	even := func(p float64, currency string) bool {
		cents := int(math.Round(p*100)) % 100
		return cents == 0 || (currency == "EUR" || currency == "GBP") && slices.Contains([]int{50, 90, 95, 98, 99}, cents)
	}
	for _, s := range a.st.Shops {
		if vatRates[s.Country] == nil || s.Status != "active" || s.Net {
			continue
		}
		n, net := 0, 0
		for _, p := range a.st.Products {
			if p.Host != s.Host || p.Retired != "" || len(p.Variants) == 0 {
				continue
			}
			if o := a.st.last[p.VID(p.Variants[0])][1]; o.Price > 0 {
				n++
				rate := vatRate(s.Country, a.cfg.vatKind(p.Category), a.today)
				if rate != 25 && !even(o.Price, s.Currency) && even(o.Price*(1+rate/100), s.Currency) {
					net++
				}
			}
		}
		if n >= 20 && float64(net) > .4*float64(n) {
			a.logf("%s: shows prices without VAT, so we add it", s.Host)
			s.Net = true
		}
	}
}
