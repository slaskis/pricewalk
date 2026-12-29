package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// A shop with far more rods than anything else. Once we have enough rods, the
// walk should go to the shelves that are still short.
func TestExploreShortShelves(t *testing.T) {
	cfg, err := loadMarket("fishing-na")
	if err != nil {
		t.Fatal(err)
	}
	cfg.DelaySeconds, cfg.ExplorePages = 0, 40
	web := &fakeWeb{mux: http.NewServeMux(), t: t}
	shelves := []struct {
		name string
		n    int
	}{{"spinning-rod", 400}, {"spinning-reel", 40}, {"crankbait-lure", 40}}
	pages := 0
	web.mux.HandleFunc("rods.com/", func(rw http.ResponseWriter, r *http.Request) {
		pages++
		if r.URL.Path == "/" {
			for _, s := range shelves {
				for i := range s.n {
					fmt.Fprintf(rw, `<a href="/products/%s-%d">x</a>`, s.name, i)
				}
			}
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/products/")
		if name == r.URL.Path {
			http.NotFound(rw, r)
			return
		}
		io.WriteString(rw, `<script type="application/ld+json">{"@type":"Product","name":"`+strings.ReplaceAll(name, "-", " ")+
			`","offers":{"price":"10.00","priceCurrency":"USD"}}</script>`)
	})
	st, err := openStore(t.TempDir(), cfg, "2026-12-28")
	if err != nil {
		t.Fatal(err)
	}
	st.Shops = nil
	st.addShop(cfg, "rods.com", "US", "2026-12-28")
	a := &App{cfg: cfg, st: st, f: newFetcher("test", 0, web), today: "2026-12-28", rng: seeded("2026-12-28")}
	a.crawl(context.Background())
	n := a.counts("rods.com")
	t.Logf("%d pages: %v", pages, n)
	for _, c := range []string{"Rods", "Reels", "Lures"} {
		if n[c] < cfg.PerShopCategory {
			t.Errorf("%d %s, not %d", n[c], c, cfg.PerShopCategory)
		}
	}
}
