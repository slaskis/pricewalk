package main

import (
	"context"
	"errors"
	"log"
	"math/rand/v2"
	"strings"
	"sync"
)

type App struct {
	cfg   *Config
	st    *Store
	f     *Fetcher
	llm   *LLM // nil without an API key; everything still runs
	today string
	rng   func(host string) *rand.Rand
	mu    sync.Mutex // guards st
}

type sample struct{ path, body, foundOn string }

func (a *App) crawl(ctx context.Context) {
	var wg sync.WaitGroup
	for _, s := range a.st.Shops {
		if s.Status == "active" {
			wg.Go(func() { a.crawlShop(ctx, s) })
		}
	}
	wg.Wait()
}

func (a *App) crawlShop(ctx context.Context, s *Shop) {
	var panel []*Product
	a.mu.Lock()
	for _, p := range a.st.Products {
		if p.Host == s.Host && p.Retired == "" {
			panel = append(panel, p)
		}
	}
	a.mu.Unlock()

	refused := func(err error) bool {
		if !errors.Is(err, errRefused) {
			return false
		}
		s.Refusals++
		if s.Refusals >= 3 {
			s.Status = "refused"
		}
		log.Printf("%s: %v, leaving it alone (%d in a row)", s.Host, err, s.Refusals)
		return true
	}

	// 1. Revisit the products we already follow.
	rng := a.rng(s.Host)
	rng.Shuffle(len(panel), func(i, j int) { panel[i], panel[j] = panel[j], panel[i] })
	seen, broken := 0, []sample{}
	for _, p := range panel {
		body, _, err := a.f.page(ctx, s, p.Path)
		if ctx.Err() != nil || refused(err) {
			return
		}
		switch {
		case errors.Is(err, errGone), errors.Is(err, errRobots):
			a.miss(p)
		case err != nil: // network trouble says nothing about the product
			log.Printf("%s%s: %v", s.Host, p.Path, err)
		case a.record(p, extract(body, p.Path, s.Rule), a.today, ""):
			seen++
		default:
			a.miss(p)
			broken = append(broken, sample{path: p.Path, body: body})
		}
	}
	// 2. If a redesign broke extraction, have a model write a new rule once.
	if len(broken) >= 3 && len(broken) > len(panel)/2 && a.learn(ctx, s, broken) {
		for _, b := range broken {
			a.consider(s, b)
		}
	}
	// 3. Wander for new products until every category is full.
	added, loaded, samples, err := a.explore(ctx, s, panel)
	if refused(err) {
		return
	}
	if err != nil {
		log.Printf("%s: %v", s.Host, err)
	}
	if added == 0 && len(panel) == 0 && len(samples) >= 3 && a.learn(ctx, s, samples) {
		for _, b := range samples {
			if a.consider(s, b) {
				added++
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	if loaded+seen == 0 {
		return // learned nothing about the shop today
	}
	s.Refusals = 0
	if added == 0 && len(panel) == 0 {
		if s.DryRuns++; s.DryRuns >= 3 {
			s.Status = "rejected"
		}
	} else {
		s.DryRuns = 0
	}
	log.Printf("%s: %d of %d prices read, %d products added", s.Host, seen, len(panel), added)
}

func (a *App) miss(p *Product) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p.Misses++; p.Misses >= 5 {
		p.Retired = a.today
	}
}

// record stores a price if the page still sells the same thing in the same currency.
func (a *App) record(p *Product, pg *Page, date, src string) bool {
	if pg == nil {
		return false
	}
	o := pg.offer(p.Variant)
	if o == nil || (o.Currency != "" && o.Currency != p.Currency) {
		return false
	}
	q, u := packSize(pg.Name)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.st.observe(Obs{Date: date, ID: p.ID(), Price: o.Price, Currency: p.Currency, Qty: q, Unit: u, Out: o.Out, Src: src})
	if src == "" {
		p.Misses = 0
	}
	return true
}

// consider adds a page to the panel if it is a product we have room for.
func (a *App) consider(s *Shop, b sample) bool {
	pg := extract(b.body, b.path, s.Rule)
	if pg == nil {
		return false
	}
	var o *Offer
	for i := range pg.Offers { // prefer something in stock
		if o == nil || o.Out && !pg.Offers[i].Out {
			o = &pg.Offers[i]
		}
	}
	if o.Currency != "" && o.Currency != s.Currency {
		return false
	}
	p := &Product{Host: s.Host, Path: b.path, Variant: o.Variant, Name: pg.Name, Brand: pg.Brand, GTIN: pg.GTIN,
		Category: a.cfg.classify(pg.Name, b.foundOn), Country: s.Country, Currency: s.Currency, Added: a.today}
	a.mu.Lock()
	n := 0
	for _, x := range a.st.Products {
		if x.ID() == p.ID() && x.Retired == "" || x.Host == p.Host && x.Path == p.Path && x.Category == excluded {
			a.mu.Unlock()
			return false
		}
		if x.Host == s.Host && x.Category == p.Category && x.Retired == "" {
			n++
		}
	}
	if n >= a.cfg.PerShopCategory {
		a.mu.Unlock()
		return false
	}
	revived := false
	for _, x := range a.st.Products {
		if x.ID() == p.ID() {
			x.Retired, x.Misses, revived = "", 0, true
			p = x
		}
	}
	if !revived {
		a.st.Products = append(a.st.Products, p)
	}
	a.mu.Unlock()
	return a.record(p, pg, a.today, "")
}

func (a *App) full(host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := map[string]int{}
	for _, p := range a.st.Products {
		if p.Host == host && p.Retired == "" {
			n[p.Category]++
		}
	}
	for _, c := range a.cfg.Categories {
		if n[c.Name] < a.cfg.PerShopCategory {
			return false
		}
	}
	return true
}

// explore is a random walk over the shop's own links. It mostly follows links
// that mention a category, and sometimes anything at all.
func (a *App) explore(ctx context.Context, s *Shop, panel []*Product) (added, loaded int, samples []sample, err error) {
	if a.full(s.Host) {
		return 0, 0, nil, nil
	}
	rng := a.rng(s.Host + "/explore")
	type link struct{ path, from string }
	hot, cold := []link{{"/", ""}}, []link{}
	seen := map[string]bool{"/": true}
	for _, p := range panel {
		seen[p.Path] = true
	}
	for n := 0; n < a.cfg.ExplorePages && len(hot)+len(cold) > 0; n++ {
		q := &hot
		if len(hot) == 0 || len(cold) > 0 && rng.IntN(5) == 0 {
			q = &cold
		}
		i := rng.IntN(len(*q))
		l := (*q)[i]
		(*q)[i] = (*q)[len(*q)-1]
		*q = (*q)[:len(*q)-1]

		body, path, err := a.f.page(ctx, s, l.path)
		if errors.Is(err, errRobots) {
			n-- // no page was loaded; the queue still shrinks
			continue
		}
		if ctx.Err() != nil || errors.Is(err, errRefused) {
			return added, loaded, samples, err
		}
		if err != nil {
			if l.path == "/" { // the shop is down, or we are offline
				return added, loaded, samples, err
			}
			continue
		}
		loaded++
		seen[path] = true
		b := sample{path, body, l.from}
		if a.consider(s, b) {
			added++
			if a.full(s.Host) {
				break
			}
		} else if path != "/" && strings.Contains(body, "$") && len(samples) < 12 && extract(body, path, s.Rule) == nil {
			samples = append(samples, b)
		}
		for _, to := range links(body, s.Host, path) {
			if seen[to] {
				continue
			}
			seen[to] = true
			if a.cfg.classify("", to) != unsorted || strings.Contains(to, "/products/") {
				hot = append(hot, link{to, path})
			} else {
				cold = append(cold, link{to, path})
			}
		}
	}
	return added, loaded, samples, nil
}
