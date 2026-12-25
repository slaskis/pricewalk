package main

import (
	"math"
	"sort"
)

type Point struct {
	Date  string  `json:"d"`
	Value float64 `json:"v"`
	N     int     `json:"n"` // products behind this step
}

type Series struct {
	Region   string  `json:"region"`
	Category string  `json:"category"` // empty for the headline
	Points   []Point `json:"points"`
}

type Mover struct {
	Name     string  `json:"name"`
	URL      string  `json:"url"`
	Host     string  `json:"host"`
	Category string  `json:"category"`
	Country  string  `json:"country"`
	Currency string  `json:"currency"`
	From     float64 `json:"from"`
	To       float64 `json:"to"`
	Pct      float64 `json:"pct"` // per unit, so it can differ from From/To
}

type Output struct {
	Topic    string   `json:"topic"`
	Updated  string   `json:"updated"`
	Shops    int      `json:"shops"`
	Products int      `json:"products"`
	Prices   int      `json:"prices"`
	Series   []Series `json:"series"`
	Movers   []Mover  `json:"movers"`
}

const (
	liveCarry = 45  // days a live price stays in the panel unseen
	histCarry = 400 // the same for sparse Common Crawl prices
	jump      = 3.0 // bigger moves must be seen twice
)

// tracker follows one product and yields the log change of its unit price.
type tracker struct {
	last    Obs
	pending *Obs
	ok      bool
}

func unitPrice(o Obs) float64 {
	if o.Qty > 0 {
		return o.Price / o.Qty
	}
	return o.Price
}

func near(a, b float64) bool { return a/b < 1.1 && b/a < 1.1 }

func (t *tracker) alive(date string) bool {
	carry := liveCarry
	if t.last.Src == "cc" {
		carry = histCarry
	}
	return t.ok && daysSince(t.last.Date, date) <= carry
}

// step returns the log ratio, and false when there is nothing comparable.
func (t *tracker) step(o Obs) (float64, bool) {
	if !t.alive(o.Date) || t.last.Currency != o.Currency || t.last.Unit != o.Unit {
		t.last, t.pending, t.ok = o, nil, true
		return 0, false
	}
	r := unitPrice(o) / unitPrice(t.last)
	if r > jump || r < 1/jump {
		if t.pending == nil || !near(unitPrice(*t.pending), unitPrice(o)) {
			t.pending = &o // could be a parse error: hold it
			return 0, true
		}
	}
	t.last, t.pending = o, nil
	return math.Log(r), true
}

// buildIndex computes a chained Jevons index. Every step compares each product
// with itself, products not seen that day carry their last price, and the
// geometric mean of the ratios moves the index.
func buildIndex(cfg *Config, products []*Product, obs []Obs) ([]Series, []Mover) {
	byID := map[string]*Product{}
	for _, p := range products {
		byID[p.ID()] = p
	}
	weights := map[string]float64{}
	for _, c := range cfg.Categories {
		weights[c.Name] = c.Weight
	}
	regions := []string{"ALL"}
	for c := range cfg.Countries {
		regions = append(regions, c)
	}
	sort.Strings(regions[1:])

	type cat struct {
		level   float64
		members map[string]bool
		out     *Series
	}
	var series []Series
	var movers []Mover
	for _, region := range regions {
		head := Series{Region: region}
		headLevel := 0.0
		cats := map[string]*cat{}
		for _, c := range cfg.Categories {
			cats[c.Name] = &cat{members: map[string]bool{}, out: &Series{Region: region, Category: c.Name}}
		}
		track := map[string]*tracker{}
		hist := map[string][]Obs{} // accepted prices, for the movers list
		for i := 0; i < len(obs); {
			date := obs[i].Date
			moved := map[string]float64{} // log ratio by product seen today
			var fresh []string
			for ; i < len(obs) && obs[i].Date == date; i++ {
				o := obs[i]
				p := byID[o.ID]
				if p == nil || cats[p.Category] == nil || region != "ALL" && p.Country != region {
					continue
				}
				t := track[o.ID]
				if t == nil {
					t = &tracker{}
					track[o.ID] = t
				}
				if r, ok := t.step(o); ok {
					moved[o.ID] = r
				} else {
					hist[o.ID] = nil
					fresh = append(fresh, o.ID)
				}
				if t.last.Date == date {
					hist[o.ID] = append(hist[o.ID], o)
				}
			}
			if len(moved)+len(fresh) == 0 {
				continue
			}
			isFresh := map[string]bool{}
			for _, id := range fresh {
				isFresh[id] = true
			}
			sum, wsum, total := 0.0, 0.0, 0
			for _, c := range cfg.Categories { // fixed order keeps runs identical
				k := cats[c.Name]
				var ids []string
				for id := range k.members {
					if !isFresh[id] && track[id].alive(date) {
						ids = append(ids, id)
					}
				}
				sort.Strings(ids)
				m := 0.0
				for _, id := range ids {
					m += moved[id] // zero when carried forward
				}
				n := len(ids)
				if n > 0 {
					m /= float64(n)
				}
				for _, id := range fresh {
					if byID[id].Category == c.Name {
						k.members[id] = true
					}
				}
				started := len(k.out.Points) > 0
				size := 0
				for id := range k.members {
					if track[id].alive(date) {
						size++
					}
				}
				if started && n > 0 {
					k.level += m
					sum += weights[c.Name] * m
					wsum += weights[c.Name]
				}
				if started || size >= cfg.MinProducts {
					k.out.Points = append(k.out.Points, Point{date, round(100 * math.Exp(k.level)), size})
					total += size
				}
			}
			if wsum > 0 {
				headLevel += sum / wsum
			}
			if total > 0 {
				head.Points = append(head.Points, Point{date, round(100 * math.Exp(headLevel)), total})
			}
		}
		series = append(series, head)
		for _, c := range cfg.Categories {
			series = append(series, *cats[c.Name].out)
		}
		if region == "ALL" && len(obs) > 0 {
			movers = findMovers(byID, hist, obs[len(obs)-1].Date)
		}
	}
	return series, movers
}

// findMovers compares each current price with the one from about 30 days ago.
func findMovers(byID map[string]*Product, hist map[string][]Obs, end string) []Mover {
	var out []Mover
	for id, h := range hist {
		if len(h) < 2 || daysSince(h[len(h)-1].Date, end) > 7 {
			continue
		}
		to := h[len(h)-1]
		from := to
		for i := len(h) - 1; i >= 0 && daysSince(h[i].Date, end) <= 75; i-- {
			from = h[i]
			if daysSince(from.Date, end) >= 30 {
				break
			}
		}
		pct := round((unitPrice(to)/unitPrice(from) - 1) * 100)
		if math.Abs(pct) < 1 {
			continue
		}
		p := byID[id]
		out = append(out, Mover{p.Name, "https://" + p.Host + p.Path, p.Host, p.Category, p.Country, p.Currency, from.Price, to.Price, pct})
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := math.Abs(out[i].Pct), math.Abs(out[j].Pct); a != b {
			return a > b
		}
		return out[i].URL < out[j].URL
	})
	return out[:min(len(out), 15)]
}

func round(v float64) float64 { return math.Round(v*100) / 100 }
