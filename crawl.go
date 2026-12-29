package main

import (
	"cmp"
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
)

type App struct {
	parts []*App // the regions, when this compares them
	cfg   *Config
	st    *Store
	f     *Fetcher
	llm   *LLM // nil without credentials; everything still runs
	today string
	rng   func(host string) *rand.Rand
	mu    sync.Mutex // guards st and lex
	lex   *Lexicon
	read  int // product pages read in this run
	low   int // those whose price is only the lowest of several
}

type sample struct{ path, body, foundOn string }

func (a *App) crawl(ctx context.Context) {
	a.lex = newLexicon(a.cfg.Ignore...)
	for _, p := range a.st.Products {
		if p.Retired == "" {
			a.lex.add(p)
		}
	}
	var wg sync.WaitGroup
	for _, s := range a.st.Shops {
		if s.Status == "active" {
			wg.Go(func() { a.crawlShop(ctx, s) })
		}
	}
	wg.Wait()
	a.logf("%d of %d product pages give only the lowest of several prices", a.low, a.read)
}

// page loads a page as a local shopper would see it. Shopify shops guess the
// country from the visitor's address, and GitHub's machines are in the US.
func (a *App) page(ctx context.Context, s *Shop, path string) (string, string, error) {
	body, final, err := a.f.page(ctx, s, path)
	if m := shopCtry.FindStringSubmatch(body); err == nil && m != nil && m[1] != s.Country && s.Query == "" {
		s.Query = "country=" + s.Country
		body, final, err = a.f.page(ctx, s, path)
	}
	return body, final, err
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
		a.logf("%s: %v, leaving it alone (%d in a row)", s.Host, err, s.Refusals)
		return true
	}

	// 1. Revisit the products we already follow, unless an earlier run today did.
	// The order changes daily, so a time limit doesn't always cut the same ones.
	a.rng(s.Host+"/panel").Shuffle(len(panel), func(i, j int) { panel[i], panel[j] = panel[j], panel[i] })
	seen, broken := 0, []sample{}
	todo := panel
	if s.Read == a.today {
		todo = nil
	}
	done := true
	for _, p := range todo {
		body, _, err := a.page(ctx, s, p.Path)
		if ctx.Err() != nil || refused(err) {
			done = false
			break
		}
		switch {
		case errors.Is(err, errGone), errors.Is(err, errRobots):
			a.miss(p)
		case err != nil: // network trouble says nothing about the product
			a.logf("%s%s: %v", s.Host, p.Path, err)
		case a.record(p, extract(body, p.Path, s.Rule), a.today, "") > 0:
			seen++
		default:
			a.miss(p)
			broken = append(broken, sample{path: p.Path, body: body})
		}
	}
	if s.Status != "active" || s.Refusals > 0 && seen == 0 && len(todo) > 0 {
		return
	}
	if done {
		s.Read = a.today
	}
	// 2. If a redesign broke extraction, have a model write a new rule once.
	if len(broken) >= 3 && len(broken) > len(panel)/2 && a.learn(ctx, s, broken) {
		for _, b := range broken {
			a.consider(s, b)
		}
	}
	// 3. Wander for new products.
	w := a.explore(ctx, s, panel)
	if refused(w.err) {
		return
	}
	if w.err != nil {
		a.logf("%s: %v", s.Host, w.err)
		if w.loaded+seen == 0 && len(panel) == 0 && ctx.Err() == nil {
			refused(errRefused) // a dead address goes the same way as a closed door
		}
	}
	if w.added == 0 && len(panel) == 0 && len(w.samples) >= 3 && a.learn(ctx, s, w.samples) {
		for _, b := range w.samples {
			if a.consider(s, b) {
				w.added++
			}
		}
	}
	a.logf("%s: %d of %d products read, %d pages walked, %d products added (%d known elsewhere)",
		s.Host, seen, len(todo), w.loaded, w.added, w.matched)
	if w.loaded+seen == 0 {
		return // learned nothing about the shop today
	}
	s.Refusals = 0
	if w.added > 0 || len(panel) > 0 {
		s.DryRuns = 0
		return
	}
	// Many small shops keep a brochure on www and the store on a subdomain.
	best := ""
	for h, n := range w.stores {
		if n >= 3 && n > w.stores[best] {
			best = h
		}
	}
	if best != "" {
		a.logf("%s: the store seems to be at %s", s.Host, best)
		s.Host = best
		return
	}
	if ctx.Err() == nil {
		if s.DryRuns++; s.DryRuns >= 3 {
			s.Status = "rejected"
		}
	}
}

func (a *App) miss(p *Product) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p.Misses++; p.Misses >= 5 {
		p.Retired = a.today
	}
}

// find pairs an offer with a variant we know, by the best identifier both have.
func (p *Product) find(o Offer, only bool) *Variant {
	if only && len(p.Variants) == 1 && (p.Variants[0].Cond == o.Cond || p.Variants[0].Key == o.Key) {
		return &p.Variants[0]
	}
	for i, get := range []func(Variant) string{
		func(v Variant) string { return v.Key },
		func(v Variant) string { return v.SKU },
		func(v Variant) string { return v.GTIN },
		func(v Variant) string { return v.MPN },
		func(v Variant) string { return strings.ToLower(v.Label) },
	} {
		want := get(o.Variant)
		if want == "" {
			continue
		}
		for j := range p.Variants {
			// A used copy shares its barcode with a new one, but never its key.
			if v := &p.Variants[j]; get(*v) == want && (i == 0 || v.Cond == o.Cond) {
				return v
			}
		}
	}
	return nil
}

// record stores the price of every variant on the page, and returns how many.
// Live pages may add variants; old snapshots only fill in known ones.
func (a *App) record(p *Product, pg *Page, date, src string) int {
	if pg == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	here := map[string]bool{}
	for _, o := range pg.Offers {
		if o.Currency != "" && o.Currency != p.Currency {
			continue
		}
		v := p.find(o, len(pg.Offers) == 1)
		if v != nil && src != "" && v.Cond != o.Cond {
			continue
		}
		if v == nil {
			if src != "" {
				continue
			}
			p.Variants = append(p.Variants, o.Variant)
			v = &p.Variants[len(p.Variants)-1]
		}
		if here[v.Key] {
			continue
		}
		here[v.Key] = true
		if src == "" { // pages gain identifiers over time
			v.Label, v.SKU = cmp.Or(o.Label, v.Label), cmp.Or(o.SKU, v.SKU)
			v.Cond = o.Cond
			v.GTIN, v.MPN = cmp.Or(o.GTIN, v.GTIN), cmp.Or(o.MPN, v.MPN)
		}
		q, u := packSize(pg.Name, o.Label, a.cfg.Contents)
		a.st.observe(Obs{Date: date, ID: p.VID(*v), Price: o.Price, Currency: p.Currency, Qty: q, Unit: u, Out: o.Out, Src: src})
		n++
	}
	if src == "" && n > 0 {
		a.read++
		if slices.ContainsFunc(pg.Offers, func(o Offer) bool { return o.from }) {
			a.low++
		}
		p.Misses = 0
		for i := range p.Variants {
			p.Variants[i].Gone = !here[p.Variants[i].Key]
		}
	}
	return n
}

// consider adds a page to the panel if it is a product we have room for. A
// product that another shop also seems to sell gets extra room.
func (a *App) consider(s *Shop, b sample) bool {
	if shelfRe.MatchString(b.path) || foreign(s.Country, b.path) {
		return false
	}
	pg := extract(b.body, b.path, s.Rule)
	if pg == nil || pg.Offers[0].Currency != "" && pg.Offers[0].Currency != s.Currency {
		return false
	}
	if a.cfg.exclude != nil && a.cfg.exclude.MatchString(fold(pg.Name)) {
		return false
	}
	p := &Product{Host: s.Host, Path: b.path, Name: pg.Name, Brand: pg.Brand, Country: s.Country, Currency: s.Currency,
		Category: a.cfg.classify(pg.Name, b.foundOn), Added: a.today, New: true}
	a.mu.Lock()
	n := 0
	var old *Product
	for _, x := range a.st.Products {
		if x.ID() == p.ID() {
			old = x
		}
		if x.Host == s.Host && x.Category == p.Category && x.Retired == "" {
			n++
		}
	}
	room := a.cfg.PerShopCategory
	if a.lex.score(s.Host, p.Brand+" "+p.Name) >= similar {
		room *= 3
	}
	if n >= room || old != nil && (old.Retired == "" || old.Category == excluded) {
		a.mu.Unlock()
		return false
	}
	if old != nil {
		p = old
		p.Retired, p.Misses, p.New = "", 0, true
	} else {
		a.st.Products = append(a.st.Products, p)
	}
	a.lex.add(p)
	a.mu.Unlock()
	return a.record(p, pg, a.today, "") > 0
}

// counts is how many products we follow in each category of a shop.
func (a *App) counts(host string) map[string]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := map[string]int{}
	for _, p := range a.st.Products {
		if p.Host == host && p.Retired == "" {
			n[p.Category]++
		}
	}
	return n
}

func (a *App) full(host string) bool {
	n := a.counts(host)
	for _, c := range a.cfg.Categories {
		if n[c.Name] < a.cfg.PerShopCategory {
			return false
		}
	}
	return true
}

type walk struct {
	added, matched, loaded int
	samples                []sample
	stores                 map[string]int
	err                    error
}

// explore is a loaded-dice walk over the shop's own links and sitemap. Each step draws a
// handful at random and takes the most promising: links that look like products
// other shops sell, then ones found deep in the shop, then category names.
func (a *App) explore(ctx context.Context, s *Shop, panel []*Product) (w walk) {
	w.stores = map[string]int{}
	budget := a.cfg.ExplorePages
	if a.full(s.Host) {
		budget /= 4 // still worth looking for overlap with other shops
	}
	rng := a.rng(s.Host + "/explore")
	type link struct {
		path, from string
		depth      int
		score      float64
		match      bool
		shelf      string
	}
	// Links to goods we have enough of from this shop come after the others. Such
	// a page is mostly thrown away, unless another shop sells the same thing.
	have := a.counts(s.Host)
	enough := func(shelf string) bool { return shelf != unsorted && have[shelf] >= a.cfg.PerShopCategory }
	promise := func(l link) float64 {
		if !l.match && enough(l.shelf) {
			return l.score - 4
		}
		return l.score
	}
	pool := []link{{path: "/"}}
	seen := map[string]bool{"/": true}
	for _, p := range panel {
		seen[p.Path] = true
	}
	for w.loaded < budget && len(pool) > 0 {
		i := -1
		if rng.IntN(3) > 0 { // two in three steps go to a known product, if any
			for j := range pool {
				if pool[j].match && (i < 0 || pool[j].score > pool[i].score) {
					i = j
				}
			}
		}
		if i < 0 {
			i = rng.IntN(len(pool))
			for range 7 {
				if j := rng.IntN(len(pool)); promise(pool[j]) > promise(pool[i]) {
					i = j
				}
			}
		}
		l := pool[i]
		pool[i] = pool[len(pool)-1]
		pool = pool[:len(pool)-1]

		body, path, err := a.page(ctx, s, l.path)
		if ctx.Err() != nil || errors.Is(err, errRefused) || err != nil && l.path == "/" {
			w.err = err
			return w
		}
		if err != nil {
			continue
		}
		if w.loaded++; w.loaded == 1 { // the front door is open, so ask for the list
			list, score := a.listed(ctx, s, seen, enough, rng)
			for _, x := range list {
				seen[x.path] = true
				k := link{path: x.path, depth: 3, score: 3, match: score[x.path] > 0, shelf: a.cfg.shelf(x.path)}
				k.score += 5 * score[x.path]
				if x.product {
					k.score += 2
				}
				if a.cfg.onTopic(x.path) {
					k.score += 3
				}
				pool = append(pool, k)
			}
		}
		seen[path] = true
		b := sample{path, body, l.from}
		if a.consider(s, b) {
			w.added++
			have = a.counts(s.Host)
			if l.match {
				w.matched++
			}
		} else if path != "/" && moneyRe.MatchString(body) && len(w.samples) < 12 && extract(body, path, s.Rule) == nil {
			w.samples = append(w.samples, b)
		}
		storefronts(body, s.Host, w.stores)
		for _, to := range links(body, s.Host, path) {
			if seen[to] || foreign(s.Country, to) {
				continue
			}
			seen[to] = true
			x := link{path: to, from: path, depth: l.depth + 1, shelf: a.cfg.shelf(to)}
			x.score = float64(min(x.depth, 3))
			if strings.Contains(to, "/products/") {
				x.score += 2
			}
			// Matters most in general stores, where few shelves are ours.
			if a.cfg.onTopic(to) {
				x.score += 3
			}
			if a.cfg.onTopic(path) {
				x.score++
			}
			a.mu.Lock()
			m := a.lex.score(s.Host, to)
			a.mu.Unlock()
			if m >= similar {
				x.match, x.score = true, x.score+5*m
			}
			pool = append(pool, x)
		}
	}
	return w
}
