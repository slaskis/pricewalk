package main

import (
	"fmt"
	"math"
	"os"
	"slices"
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
