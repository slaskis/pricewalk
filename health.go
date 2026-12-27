package main

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"time"
)

// Two checks on ourselves, made on every publish. They only report: what they
// find may be real, and then the index should follow it.

// warn writes a line that GitHub also shows on the page of the run.
func (c *Config) warn(format string, args ...any) {
	s := "[" + c.Market + "] " + fmt.Sprintf(format, args...)
	if os.Getenv("GITHUB_ACTIONS") != "" {
		s = "::warning::" + s
	}
	fmt.Println(s)
}

// replay repeats every current price a day later and tells what that does to the
// index. Nothing changed, so nothing should move. What does move is a jump that
// waits to be seen twice, or a price that we have begun to read in another way.
func replay(cfg *Config, products []*Product, obs []Obs, now []Series, today string) (out []string) {
	day, err := time.Parse(time.DateOnly, today)
	if err != nil {
		return nil
	}
	tomorrow := day.AddDate(0, 0, 1).Format(time.DateOnly)
	active := map[string]bool{}
	for _, p := range products {
		for _, v := range p.Variants {
			active[p.VID(v)] = p.Retired == "" && !v.Gone
		}
	}
	last := map[string]Obs{}
	for _, o := range obs {
		last[o.ID] = o
	}
	next := slices.Clone(obs)
	for _, o := range obs { // in this order, so that runs are identical
		if l := last[o.ID]; active[o.ID] && l.Src == "" && l.Date == o.Date {
			l.Date = tomorrow
			next = append(next, l)
			delete(active, o.ID)
		}
	}
	then, _ := buildIndex(cfg, products, next, tomorrow)
	for i, s := range now {
		if len(s.Points) == 0 {
			continue
		}
		a, b := s.Points[len(s.Points)-1].Value, then[i].Points[len(then[i].Points)-1].Value
		if math.Abs(b/a-1) >= .002 {
			name := s.Category
			if name == "" {
				name = "all categories"
			}
			out = append(out, fmt.Sprintf("%s, %s: %.2f would become %.2f tomorrow with no price changed", s.Region, name, a, b))
		}
	}
	return out
}

// lockstep finds shops where a large part of the products moved by the same
// ratio on the last day. That is a sale on everything, or a shop that began to
// leave out VAT or to show another currency. Each step is far too small for the
// guard on single prices.
func lockstep(products []*Product, obs []Obs) (out []string) {
	const enough, share, same = 8, .4, .01
	day := ""
	for _, o := range obs {
		if o.Src == "" && !o.made {
			day = max(day, o.Date)
		}
	}
	byID, size := map[string]*Product{}, map[string]int{}
	for _, p := range products {
		if p.Retired != "" || p.Category == excluded {
			continue
		}
		size[p.Host]++
		for _, v := range p.Variants {
			byID[p.VID(v)] = p
		}
	}
	prev, moved := map[string]Obs{}, map[string]map[*Product]float64{}
	for _, o := range obs {
		p := byID[o.ID]
		if p == nil || o.Src != "" || o.made {
			continue
		}
		if q, ok := prev[o.ID]; ok && o.Date == day && q.Price != o.Price {
			if moved[p.Host] == nil {
				moved[p.Host] = map[*Product]float64{}
			}
			moved[p.Host][p] = math.Log(o.Price / q.Price) // one vote per product
		}
		prev[o.ID] = o
	}
	for host, m := range moved {
		var r []float64
		for _, v := range m {
			r = append(r, v)
		}
		slices.Sort(r)
		best, at := 0, 0.0
		for i, j := 0, 0; j < len(r); j++ {
			for r[j]-r[i] > same {
				i++
			}
			if j-i+1 > best {
				best, at = j-i+1, r[(i+j)/2]
			}
		}
		if best >= enough && float64(best) >= share*float64(size[host]) {
			out = append(out, fmt.Sprintf("%s: %d of %d products moved by about %+.0f%% on %s. A sale, or do we read its prices wrong?",
				host, best, size[host], (math.Exp(at)-1)*100, day))
		}
	}
	slices.Sort(out)
	return out
}

// HealthReport is written to health.json at publish time so thin countries,
// shop attrition, and identifier coverage are easy to track without extra runs.
type HealthReport struct {
	Updated string         `json:"updated"`
	Markets []MarketHealth `json:"markets"`
}

type MarketHealth struct {
	Market      string          `json:"market"`
	Name        string          `json:"name"`
	MinProducts int             `json:"min_products"`
	MinShops    int             `json:"min_shops"`
	Live        int             `json:"live"`      // region-level categories with a live index
	Total       int             `json:"total"`     // total categories in this market
	CodedPct    int             `json:"coded_pct"` // % of active products with a GTIN or MPN
	Countries   []CountryHealth `json:"countries"`
}

type CountryHealth struct {
	Country    string      `json:"country"`
	Active     int         `json:"active_shops"`
	Refused    int         `json:"refused_shops,omitempty"`
	Dry        int         `json:"dry_shops,omitempty"`
	Products   int         `json:"products"`
	Live       int         `json:"live"`
	Total      int         `json:"total"`
	Categories []CatHealth `json:"categories"`
}

type CatHealth struct {
	Category string `json:"category"`
	Products int    `json:"products"`
	Shops    int    `json:"shops"`
	Live     bool   `json:"live"`
}

func marketHealth(cfg *Config, st *Store, obs []Obs, series []Series, today string) MarketHealth {
	live := map[string]bool{}
	for _, s := range series {
		if s.Category != "" && len(s.Points) > 0 {
			live[s.Region+"\x00"+s.Category] = true
		}
	}
	last := map[string]Obs{}
	for _, o := range obs {
		last[o.ID] = o
	}
	alive := func(p *Product) bool {
		for _, v := range p.Variants {
			if v.Cond != "" {
				continue // used/refurbished variants stay outside the index
			}
			o, ok := last[p.VID(v)]
			if !ok || o.Out {
				continue
			}
			carry := liveCarry
			if o.Src == "cc" {
				carry = histCarry
			}
			if daysSince(o.Date, today) <= carry {
				return true
			}
		}
		return false
	}
	activeHost := map[string]bool{}
	countryProd := map[string]int{}
	catProd := map[string]int{}
	catShops := map[string]map[string]bool{}
	totalActive, coded := 0, 0
	for _, p := range st.Products {
		if p.Retired != "" || p.Category == excluded || p.Category == unsorted {
			continue
		}
		totalActive++
		activeHost[p.Host] = true
		for _, v := range p.Variants {
			if !v.Gone && (v.GTIN != "" || v.MPN != "") {
				coded++
				break
			}
		}
		if !alive(p) {
			continue
		}
		countryProd[p.Country]++
		key := p.Country + "\x00" + p.Category
		catProd[key]++
		if catShops[key] == nil {
			catShops[key] = map[string]bool{}
		}
		catShops[key][p.Host] = true
	}
	mh := MarketHealth{
		Market:      cfg.Market,
		Name:        cfg.title(),
		MinProducts: cfg.MinProducts,
		MinShops:    cfg.MinShops,
		Total:       len(cfg.Categories),
	}
	if totalActive > 0 {
		mh.CodedPct = (coded*100 + totalActive/2) / totalActive
	}
	for _, c := range cfg.Categories {
		if live["ALL\x00"+c.Name] {
			mh.Live++
		}
	}
	for _, code := range slices.Sorted(maps.Keys(cfg.Countries)) {
		ch := CountryHealth{
			Country:  code,
			Products: countryProd[code],
			Total:    len(cfg.Categories),
		}
		for _, s := range st.Shops {
			if s.Country != code {
				continue
			}
			switch {
			case activeHost[s.Host]:
				ch.Active++
			case s.Status == "refused" || s.Refusals > 0:
				ch.Refused++
			case s.Status != "rejected":
				ch.Dry++
			}
		}
		for _, c := range cfg.Categories {
			key := code + "\x00" + c.Name
			isLive := live[key]
			if isLive {
				ch.Live++
			}
			ch.Categories = append(ch.Categories, CatHealth{
				Category: c.Name,
				Products: catProd[key],
				Shops:    len(catShops[key]),
				Live:     isLive,
			})
		}
		mh.Countries = append(mh.Countries, ch)
	}
	return mh
}

// formatHealth renders a compact Markdown summary of line depth and shop health
// for the GitHub Actions run page.
func formatHealth(markets []MarketHealth, today string) string {
	var regLive, regTotal, ctyLive, ctyTotal, needShops, needProds int
	for _, m := range markets {
		regLive += m.Live
		regTotal += m.Total
		for _, co := range m.Countries {
			ctyLive += co.Live
			ctyTotal += co.Total
			for _, cat := range co.Categories {
				if cat.Live {
					continue
				}
				if cat.Products >= m.MinProducts && cat.Shops < m.MinShops {
					needShops++
				} else {
					needProds++
				}
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "### Market depth (%s)\n\n", today)
	fmt.Fprintf(&b, "Region lines: **%d/%d** live · Country lines: **%d/%d** live (**%d** waiting on shops, **%d** on products)\n\n",
		regLive, regTotal, ctyLive, ctyTotal, needShops, needProds)
	b.WriteString("| Market | Region | Countries | Shops (active / refused / dry) | Coded | Closest waiting country lines |\n")
	b.WriteString("|---|---:|---:|---:|---:|---|\n")
	for _, m := range markets {
		var cLive, cTotal, act, ref, dry int
		type spot struct {
			country, cat    string
			products, shops int
			onlyShops       bool
		}
		var waiting []spot
		for _, co := range m.Countries {
			cLive += co.Live
			cTotal += co.Total
			act += co.Active
			ref += co.Refused
			dry += co.Dry
			for _, cat := range co.Categories {
				if cat.Live || cat.Products == 0 {
					continue
				}
				waiting = append(waiting, spot{
					country:   co.Country,
					cat:       cat.Category,
					products:  cat.Products,
					shops:     cat.Shops,
					onlyShops: cat.Products >= m.MinProducts && cat.Shops < m.MinShops,
				})
			}
		}
		slices.SortFunc(waiting, func(a, b spot) int {
			if a.onlyShops != b.onlyShops {
				if a.onlyShops {
					return -1
				}
				return 1
			}
			if a.onlyShops {
				if c := cmp.Compare(b.shops, a.shops); c != 0 {
					return c
				}
			}
			if c := cmp.Compare(b.products, a.products); c != 0 {
				return c
			}
			if c := cmp.Compare(b.shops, a.shops); c != 0 {
				return c
			}
			return cmp.Compare(a.country+a.cat, b.country+b.cat)
		})
		var closest []string
		for _, w := range waiting[:min(3, len(waiting))] {
			closest = append(closest, fmt.Sprintf("%s %s (%dp/%ds)", w.country, w.cat, w.products, w.shops))
		}
		fmt.Fprintf(&b, "| %s | %d/%d | %d/%d | %d / %d / %d | %d%% | %s |\n",
			m.Name, m.Live, m.Total, cLive, cTotal, act, ref, dry, m.CodedPct, strings.Join(closest, ", "))
	}
	return b.String()
}

func writeStepSummary(md string) error {
	path := os.Getenv("GITHUB_STEP_SUMMARY")
	if path == "" || md == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(md)
	return errors.Join(werr, f.Close())
}
