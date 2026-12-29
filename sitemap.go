package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"html"
	"io"
	"math/rand/v2"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// A sitemap is the list of pages a shop hands to search engines. Reading it
// finds products faster than following links, with fewer visits to the shop.

const (
	sitemapFiles = 8     // files read per shop and run; big shops have hundreds
	sitemapLinks = 20000 // links kept per shop
	sitemapBytes = 20 << 20
)

var sitemapTurn = make(chan bool, 8) // big files, so not all shops at once

type sitemap struct {
	once  sync.Once
	files int
	links []siteLink
}

type siteLink struct {
	path    string
	product bool // from a file that says it lists products
}

var (
	locRe     = regexp.MustCompile(`(?is)<loc>\s*(?:<!\[CDATA\[)?\s*(.*?)\s*(?:\]\]>)?\s*</loc>`)
	indexRe   = regexp.MustCompile(`(?i)<sitemapindex[\s>]`)
	goodsRe   = regexp.MustCompile(`(?i)produ[ck]t|produit|artikel|\bitems?\b|varor|\bpdp`)
	aboutThem = regexp.MustCompile(`(?i)(produ[ck]ts?|produits?|items?|artikel)[-_]?(cat|tag|review|avis|image|video|brand|marque|type|collection)|categor|kategor`)
	notGoods  = regexp.MustCompile(`(?i)image|video|blog|news|actualite|article\b|post|page|cms|content|brand|marke|marque|author|store|magasin|review|avis|tag|categor|kategor|collection|manufacturer|guide|magazin`)
)

// sitemap reads a shop's sitemap once per run and country, for every market,
// since a shop in two countries lists other pages in each. The order is
// drawn anew each day, so over time all files of a big shop get their turn.
func (f *Fetcher) sitemap(ctx context.Context, s *Shop, rng *rand.Rand) *sitemap {
	f.mu.Lock()
	key := s.Host + " " + s.Country
	m := f.sitemaps[key]
	if m == nil {
		m = &sitemap{}
		f.sitemaps[key] = m
	}
	f.mu.Unlock()
	m.once.Do(func() { f.readSitemap(ctx, s, rng, m) })
	return m
}

func (f *Fetcher) readSitemap(ctx context.Context, s *Shop, rng *rand.Rand, m *sitemap) {
	rb, err := f.robotsFor(ctx, s.Host)
	if err != nil {
		return
	}
	todo := slices.Clone(rb.sitemaps)
	if len(todo) == 0 {
		todo = []string{"https://" + s.Host + "/sitemap.xml"}
	}
	asked, seen := map[string]bool{}, map[string]bool{}
	for len(todo) > 0 && m.files < sitemapFiles {
		// Files of products first, and any one of those.
		rng.Shuffle(len(todo), func(i, j int) { todo[i], todo[j] = todo[j], todo[i] })
		slices.SortStableFunc(todo, func(a, b string) int { return fileRank(a) - fileRank(b) })
		at := todo[0]
		todo = todo[1:]
		u, err := url.Parse(at)
		if err != nil || asked[at] || bareHost(u.Host) != bareHost(s.Host) || foreign(s.Country, u.Path) || !rb.allowed(u.RequestURI()) {
			continue
		}
		asked[at] = true
		if f.wait(ctx, s.Host, max(f.delay, rb.delay)) != nil {
			return
		}
		m.files++
		u.Scheme = "https"
		select {
		case sitemapTurn <- true:
		case <-ctx.Done():
			return
		}
		code, _, b, err := f.get(ctx, u.String(), nil, sitemapBytes)
		<-sitemapTurn
		if err != nil || code != 200 {
			switch code {
			case 401, 403: // not for us, though the shop itself may be open
				return
			case 429, 503: // too busy for more of us today, pages included
				f.mu.Lock()
				f.closed[s.Host] = true
				f.mu.Unlock()
				return
			}
			continue
		}
		if bytes.HasPrefix(b, []byte{0x1f, 0x8b}) {
			z, err := gzip.NewReader(bytes.NewReader(b))
			if err != nil {
				continue
			}
			b, _ = io.ReadAll(io.LimitReader(z, sitemapBytes)) // half a file is still useful
		}
		index, product := indexRe.Match(b[:min(len(b), 4096)]), fileRank(at) == 0
		for _, x := range locRe.FindAllSubmatch(b, -1) {
			loc := html.UnescapeString(string(x[1]))
			if index {
				if fileRank(loc) < 2 {
					todo = append(todo, loc)
				}
				continue
			}
			u, err := url.Parse(loc)
			if err != nil || bareHost(u.Host) != bareHost(s.Host) {
				continue
			}
			p := strings.Clone(cleanPath(u))
			if !seen[p] && rb.allowed(p) && !assetRe.MatchString(p) && !boringRe.MatchString(p) && !foreign(s.Country, p) {
				seen[p] = true
				m.links = append(m.links, siteLink{p, product})
			}
		}
	}
	rng.Shuffle(len(m.links), func(i, j int) { m.links[i], m.links[j] = m.links[j], m.links[i] })
	if len(m.links) > sitemapLinks {
		m.links = slices.Clone(m.links[:sitemapLinks])
	}
}

// fileRank is 0 for a list of products, 1 for one that doesn't say, and 2 for a
// list of something else.
func fileRank(u string) int {
	x, err := url.Parse(u)
	if err != nil {
		return 2
	}
	u = x.RequestURI() // the shop's name says nothing
	file := x.Path[strings.LastIndex(x.Path, "/")+1:]
	switch {
	case aboutThem.MatchString(file):
		return 2
	case goodsRe.MatchString(u) && !strings.Contains(strings.ToLower(u), "image"):
		return 0
	case notGoods.MatchString(file):
		return 2
	}
	return 1
}

// listed picks what is worth a visit for this market: pages that look like
// products other shops sell, then ones that name our goods. In a shop where
// many names do, the others are likely ours too, such as a reel called Stradic.
// Goods the shop has enough of come last.
func (a *App) listed(ctx context.Context, s *Shop, known map[string]bool, enough func(shelf string) bool, rng *rand.Rand) (out []siteLink, matched map[string]float64) {
	const most = 600
	start := time.Now()
	m := a.f.sitemap(ctx, s, a.rng(s.Host+"/sitemap"))
	matched = map[string]float64{}
	var named, rest, last []siteLink
	goods, ours := 0, 0
	for _, l := range m.links {
		on := a.cfg.onTopic(l.path)
		if l.product {
			goods++
			if on {
				ours++
			}
		}
		if known[l.path] || shelfRe.MatchString(l.path) {
			continue
		}
		a.mu.Lock()
		score := a.lex.score(s.Host, l.path)
		a.mu.Unlock()
		switch {
		case score >= similar:
			matched[l.path] = score
			out = append(out, l)
		case on && enough(a.cfg.shelf(l.path)):
			last = append(last, l)
		case on:
			named = append(named, l)
		case l.product:
			rest = append(rest, l)
		}
	}
	slices.SortStableFunc(out, func(x, y siteLink) int {
		switch a, b := matched[x.path], matched[y.path]; {
		case a > b:
			return -1
		case a < b:
			return 1
		}
		return 0
	})
	out = append(out[:min(len(out), most/2)], named...)
	if ours*10 >= goods && goods > 0 {
		out = append(out, rest...)
	}
	out = append(out, last...)
	out = out[:min(len(out), most)]
	if m.files > 0 {
		a.logf("%s: %d pages in %d sitemap files, %d worth a visit, %d known elsewhere (%s)",
			s.Host, len(m.links), m.files, len(out), len(matched), time.Since(start).Round(time.Second))
	}
	return out, matched
}
