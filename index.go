package main

import (
	"math"
	"slices"
	"sort"
)

type Point struct {
	Date  string  `json:"d"`
	Value float64 `json:"v"`
	N     int     `json:"n"`            // products behind this step
	Low   float64 `json:"lo,omitempty"` // the band, where it is not just the value
	High  float64 `json:"hi,omitempty"`
}

type Series struct {
	Region   string  `json:"region"`
	Category string  `json:"category"` // empty for the headline
	Points   []Point `json:"points"`
	Fitted   float64 `json:"fitted,omitempty"` // the last value by another method, for categories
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
	Name     string           `json:"name"`
	Topic    string           `json:"topic"`
	Tax      string           `json:"tax"`
	Coicop   string           `json:"coicop"`
	Updated  string           `json:"updated"`
	Shops    int              `json:"shops"`
	Products int              `json:"products"`
	Prices   int              `json:"prices"`
	Series   []Series         `json:"series"`
	Net      []Series         `json:"net,omitempty"` // without tax, where that differs
	Movers   []Mover          `json:"movers"`
	Official []OfficialSeries `json:"official,omitempty"`
}

const (
	liveCarry = 45   // days a live price stays in the panel unseen
	histCarry = 400  // the same for sparse Common Crawl prices
	jump      = 3.0  // bigger moves must be seen twice
	misread   = 50.0 // no price moves this much: one of the two was read wrong
)

// tracker follows one product and yields the log change of its unit price.
type tracker struct {
	last    Obs
	pending *Obs
	ok      bool
	out     bool // sold out, so waiting outside the panel
}

func unitPrice(o Obs) float64 {
	if o.Qty > 0 {
		return o.Price / o.Qty
	}
	return o.Price
}

func isJump(r float64) bool { return r > jump || r < 1/jump }

func near(a, b float64) bool { return a/b < 1.1 && b/a < 1.1 }

func (t *tracker) alive(date string) bool {
	carry := liveCarry
	if t.last.Src == "cc" {
		carry = histCarry
	}
	return t.ok && !t.out && daysSince(t.last.Date, date) <= carry
}

// step returns the log ratio, and false when there is nothing comparable.
func (t *tracker) step(o Obs) (float64, bool) {
	if !t.alive(o.Date) || t.last.Currency != o.Currency || t.last.Unit != o.Unit {
		t.last, t.pending, t.ok = o, nil, true
		return 0, false
	}
	r := unitPrice(o) / unitPrice(t.last)
	if isJump(r) && !isJump(o.Price/t.last.Price) {
		// The pack jumped, not the price. Shops don't sell twelve for the price of
		// one: we read the size differently, or it is another item now.
		t.last, t.pending = o, nil
		return 0, false
	}
	if isJump(r) {
		if t.pending == nil || !near(unitPrice(*t.pending), unitPrice(o)) {
			t.pending = &o // could be a parse error: hold it
			return 0, true
		}
		if r > misread || r < 1/misread {
			// Seen twice, so this one is right and the last one wasn't. Start over.
			t.last, t.pending = o, nil
			return 0, false
		}
	}
	t.last, t.pending = o, nil
	return math.Log(r), true
}

// buildIndex computes a chained Jevons index. Every step compares each product
// with itself, products not seen that day carry their last price, and the
// geometric mean of the ratios moves the index. Sold-out products wait outside.
// Variants of one product share a single vote, so 64 line weights on one page
// don't outweigh a reel.
func buildIndex(cfg *Config, products []*Product, obs []Obs, today string) ([]Series, []Mover) {
	byID := map[string]*Product{}
	for _, p := range products {
		for _, v := range p.Variants {
			if v.Cond != "" {
				continue // used prices follow supply, not the shop's price list
			}
			byID[p.VID(v)] = p
		}
	}
	share := map[string]float64{}
	for _, c := range cfg.Categories {
		share[c.Name] = c.Weight
	}
	regions := []string{"ALL"}
	for c := range cfg.Countries {
		regions = append(regions, c)
	}
	sort.Strings(regions[1:])

	type cat struct {
		level   float64
		draws   weights
		members map[string]bool
		spells  map[*Product]int
		logs    map[*Product]float64
		snaps   []snapshot
		out     *Series
	}
	var series []Series
	var movers []Mover
	lots := newLottery()
	for _, region := range regions {
		head := Series{Region: region}
		headLevel := 0.0
		var headDraws weights
		cats := map[string]*cat{}
		for _, c := range cfg.Categories {
			cats[c.Name] = &cat{members: map[string]bool{}, spells: map[*Product]int{}, logs: map[*Product]float64{}, out: &Series{Region: region, Category: c.Name}}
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
				// A clearance price on the last few, or a stale one on an empty
				// shelf, isn't what the product costs. Once it is back, it is
				// compared with its last price in stock.
				if t.out = o.Out; o.Out {
					continue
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
			var sums weights
			for _, c := range cfg.Categories { // fixed order keeps runs identical
				k := cats[c.Name]
				var ids []string
				for id := range k.members {
					if !isFresh[id] && track[id].alive(date) {
						ids = append(ids, id)
					}
				}
				sort.Strings(ids)
				move, counts := map[*Product]float64{}, map[*Product]float64{}
				var ps []*Product
				for _, id := range ids {
					p := byID[id]
					if counts[p] == 0 {
						ps = append(ps, p)
					}
					move[p] += moved[id] // zero when carried forward
					counts[p]++
				}
				m, n := 0.0, len(ps)
				for _, p := range ps {
					move[p] /= counts[p]
					m += move[p] / float64(n)
					k.logs[p] += move[p]
				}
				for _, id := range fresh {
					if p := byID[id]; p.Category == c.Name {
						if counts[p] == 0 {
							k.spells[p]++
						}
						k.members[id] = true
					}
				}
				started := len(k.out.Points) > 0
				alive := map[*Product]bool{}
				for id := range k.members {
					if track[id].alive(date) {
						alive[byID[id]] = true
					}
				}
				size := len(alive)
				shops := map[string]bool{}
				for p := range alive {
					shops[p.Host] = true
				}
				if started && n > 0 {
					k.level += m
					sum += share[c.Name] * m
					wsum += share[c.Name]
					w := lots.step(ps, move)
					for i := range w {
						k.draws[i] += w[i]
						sums[i] += share[c.Name] * w[i]
					}
				}
				if started || size >= cfg.MinProducts && len(shops) >= cfg.MinShops {
					k.out.Points = append(k.out.Points, point(date, k.level, k.draws, size))
					total += size
					snap := snapshot{date, map[spell]float64{}}
					for p := range alive {
						snap.levels[spell{p, k.spells[p]}] = k.logs[p]
					}
					// The start, then the last day of each month.
					if j := len(k.snaps) - 1; j > 0 && k.snaps[j].date[:7] == date[:7] {
						k.snaps[j] = snap
					} else {
						k.snaps = append(k.snaps, snap)
					}
				}
			}
			if wsum > 0 {
				headLevel += sum / wsum
				for i := range sums {
					headDraws[i] += sums[i] / wsum
				}
			}
			if total > 0 {
				head.Points = append(head.Points, point(date, headLevel, headDraws, total))
			}
		}
		// Prices are stored when they change, so quiet days end flat.
		settle := func(s *Series) {
			if n := len(s.Points); n > 0 && s.Points[n-1].Date < today {
				p := s.Points[n-1]
				p.Date = today
				s.Points = append(s.Points, p)
			}
		}
		settle(&head)
		series = append(series, head)
		for _, c := range cfg.Categories {
			k := cats[c.Name]
			settle(k.out)
			if len(k.out.Points) > 0 {
				k.out.Fitted = fitted(k.snaps)
			}
			series = append(series, *cats[c.Name].out)
		}
		if region == "ALL" {
			movers = findMovers(byID, hist, today)
		}
	}
	return series, movers
}

// findMovers compares each current price with the one from about 30 days ago.
func findMovers(byID map[string]*Product, hist map[string][]Obs, end string) []Mover {
	var out []Mover
	for id, h := range hist {
		if len(h) < 2 || byID[id].Retired != "" {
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
		name := p.Name
		for _, v := range p.Variants {
			if p.VID(v) == id && v.Label != "" {
				name += ", " + v.Label
			}
		}
		out = append(out, Mover{name, "https://" + p.Host + p.Path, p.Host, p.Category, p.Country, p.Currency, from.Price, to.Price, pct})
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := math.Abs(out[i].Pct), math.Abs(out[j].Pct); a != b {
			return a > b
		}
		return out[i].URL+out[i].Name < out[j].URL+out[j].Name
	})
	once := map[string]bool{} // one line per product
	out = slices.DeleteFunc(out, func(m Mover) bool {
		dup := once[m.URL]
		once[m.URL] = true
		return dup
	})
	return out[:min(len(out), 15)]
}

func round(v float64) float64 { return math.Round(v*100) / 100 }
