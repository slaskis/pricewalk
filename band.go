package main

import (
	"hash/fnv"
	"math"
	"math/rand/v2"
	"slices"
)

// The index rests on the shops and products we happened to find. To show how
// much that matters, it is computed again with other weights: as if some shops,
// and some products in them, had been drawn more often and others hardly at all
// (a Bayesian bootstrap in two stages). Nine in ten of those lines stay within
// the band. Shops are drawn as a whole, since one shop's prices move together.
const draws = 100

type weights [draws]float64

func drawn(key string) *weights {
	h := fnv.New64a()
	h.Write([]byte(key))
	rng := rand.New(rand.NewPCG(h.Sum64(), 1)) // the same every day, so the band doesn't flicker
	var w weights
	for i := range w {
		w[i] = rng.ExpFloat64()
	}
	return &w
}

type lottery struct {
	shops    map[string]*weights
	products map[*Product]*weights
}

func newLottery() *lottery {
	return &lottery{map[string]*weights{}, map[*Product]*weights{}}
}

func (l *lottery) weights(p *Product) *weights {
	w := l.products[p]
	if w == nil {
		s := l.shops[p.Host]
		if s == nil {
			s = drawn(p.Host)
			l.shops[p.Host] = s
		}
		w = drawn(p.ID())
		for i := range w {
			w[i] *= s[i]
		}
		l.products[p] = w
	}
	return w
}

// step is the mean of the moves under each draw.
func (l *lottery) step(ps []*Product, move map[*Product]float64) (out weights) {
	quiet := true
	for _, p := range ps {
		quiet = quiet && move[p] == 0
	}
	if quiet {
		return out
	}
	var all weights
	for _, p := range ps {
		w, m := l.weights(p), move[p]
		for i := range w {
			all[i] += w[i]
			out[i] += w[i] * m
		}
	}
	for i := range out {
		out[i] /= all[i]
	}
	return out
}

// point adds the band to a value of the index.
func point(date string, level float64, w weights, n int) Point {
	p := Point{Date: date, Value: round(100 * math.Exp(level)), N: n}
	s := w[:]
	slices.Sort(s)
	lo, hi := round(100*math.Exp(s[draws/20])), round(100*math.Exp(s[draws-1-draws/20]))
	if lo != p.Value || hi != p.Value {
		p.Low, p.High = min(lo, p.Value), max(hi, p.Value)
	}
	return p
}

// spell is one unbroken stretch of a product in the panel.
type spell struct {
	p *Product
	n int
}

type snapshot struct {
	date   string
	levels map[spell]float64 // log price, on a scale of its own per spell
}

// fitted is the end value by another method, as a check on the chained one. A
// chain can drift: if the panel doubles between a sale and its end, the fall
// weighs twice as much as the rise. Here all months are fitted at once, with a
// level per product and one per month (time-product dummies), so a price that
// comes back to where it was leaves far less of a trace. A wide gap between the
// two means the chain can't be trusted; a narrow one is no proof that it can.
func fitted(snaps []snapshot) float64 {
	if len(snaps) < 2 {
		return 100
	}
	type cell struct {
		t int
		v float64
	}
	by := map[spell][]cell{}
	n := make([]float64, len(snaps))
	for t, s := range snaps {
		for k, v := range s.levels {
			by[k] = append(by[k], cell{t, v})
		}
	}
	var rows [][]cell
	for _, r := range by {
		if len(r) > 1 { // seen once, it says nothing about change
			rows = append(rows, r)
			for _, c := range r {
				n[c.t]++
			}
		}
	}
	d := make([]float64, len(snaps))
	for range 5000 {
		next := make([]float64, len(d))
		for _, r := range rows {
			a := 0.0
			for _, c := range r {
				a += (c.v - d[c.t]) / float64(len(r))
			}
			for _, c := range r {
				next[c.t] += c.v - a
			}
		}
		moved := 0.0
		for t := range next {
			if n[t] > 0 {
				next[t] /= n[t]
			}
		}
		for t := range next {
			next[t] -= next[0]
			moved = max(moved, math.Abs(next[t]-d[t]))
		}
		d = next
		if moved < 1e-7 {
			break
		}
	}
	return round(100 * math.Exp(d[len(d)-1]))
}
