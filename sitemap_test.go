package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestSitemap(t *testing.T) {
	for u, want := range map[string]int{"https://x.com/sitemap.xml": 1, "https://x.com/sitemap_products_1.xml?from=1&to=9": 0, "https://x.com/sitemap.xml?page=2": 1,
		"https://productshop.com/sitemap-blog.xml": 2, "https://x.com/product-images.xml": 2, "https://x.de/sitemap/artikel-3.xml.gz": 0, "https://x.com/store/sitemap.xml": 1,
		"https://x.com/product-categories.xml": 2, "https://x.com/product_cat-sitemap.xml": 2, "https://x.com/product-tags.xml": 2, "https://x.com/product-reviews.xml": 2, "https://x.com/products-page-1.xml": 0,
		"https://x.fr/sitemap-produits-1.xml": 0, "https://x.fr/sitemap-marques.xml": 2, "https://x.fr/produits-avis.xml": 2} {
		if got := fileRank(u); got != want {
			t.Errorf("%s: %d, want %d", u, got, want)
		}
	}
	cfg, err := loadMarket("fishing-na")
	if err != nil {
		t.Fatal(err)
	}
	cfg.DelaySeconds = 0
	web := &fakeWeb{mux: http.NewServeMux(), calls: map[string]int{}, t: t}
	var mu sync.Mutex
	got := map[string]int{}
	serve := func(path, body string) {
		web.mux.HandleFunc("map.com"+path, func(rw http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got[r.URL.Path]++
			mu.Unlock()
			io.WriteString(rw, body)
		})
	}
	var z bytes.Buffer
	gz := gzip.NewWriter(&z)
	io.WriteString(gz, `<urlset>`)
	for i := range 8 {
		fmt.Fprintf(gz, `<url><loc>https://www.map.com/p/item-%d?a=1&amp;b=2</loc><image:image><image:loc>https://www.map.com/i.jpg</image:loc></image:image></url>`, i)
	}
	io.WriteString(gz, `<url><loc>https://www.map.com/p/spinning-rod-9</loc></url><url><loc>https://elsewhere.com/p/spinning-rod-1</loc></url>`+
		`<url><loc>https://www.map.com/secret/spinning-rod</loc></url><url><loc>https://www.map.com/fr/p/spinning-rod</loc></url></urlset>`)
	gz.Close()
	serve("/robots.txt", "User-agent: *\nDisallow: /secret\nDisallow: /private.xml\nSitemap: https://www.map.com/index.xml\nSitemap: https://www.map.com/private.xml\n\nUser-agent: badbot\nDisallow: /")
	serve("/index.xml", `<?xml version="1.0"?><sitemapindex><sitemap><loc>https://www.map.com/blog-sitemap.xml</loc></sitemap><sitemap><loc><![CDATA[ https://www.map.com/products.xml.gz ]]></loc></sitemap></sitemapindex>`)
	serve("/products.xml.gz", z.String())
	web.mux.HandleFunc("map.com/", func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			t.Errorf("should not ask for %s", r.URL)
		}
		io.WriteString(rw, "no links here")
	})
	serve("/p/", "")
	web.mux = func() *http.ServeMux { // the same shop with and without www, and real product pages
		inner, outer := web.mux, http.NewServeMux()
		outer.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
			r.Host = strings.TrimPrefix(r.Host, "www.")
			var i int
			if n, _ := fmt.Sscanf(r.URL.Path, "/p/item-%d", &i); n == 1 {
				io.WriteString(rw, productHTML("ld", i, 1))
				return
			}
			inner.ServeHTTP(rw, r)
		})
		return outer
	}()
	st, err := openStore(t.TempDir(), cfg, "2026-12-27")
	if err != nil {
		t.Fatal(err)
	}
	st.Shops = nil
	st.addShop(cfg, "map.com", "US", "2026-12-27")
	a := &App{cfg: cfg, st: st, f: newFetcher("test", 0, web), today: "2026-12-27", rng: seeded("2026-12-27")}
	a.crawl(context.Background())
	if len(st.Products) != 8 {
		t.Errorf("%d products", len(st.Products))
	}
	a.crawl(context.Background())
	if got["/index.xml"] != 1 || got["/products.xml.gz"] != 1 || got["/private.xml"] != 0 || got["/blog-sitemap.xml"] != 0 {
		t.Errorf("asked for %v", got)
	}
}

// A shop that turns us away at its sitemap is not asked for the next file.
func TestSitemapRefused(t *testing.T) {
	for code, open := range map[int]bool{403: true, 503: false} {
		n := 0
		web := &fakeWeb{mux: http.NewServeMux(), t: t}
		web.mux.HandleFunc("shut.com/robots.txt", func(rw http.ResponseWriter, r *http.Request) {
			io.WriteString(rw, "Sitemap: https://shut.com/a.xml\nSitemap: https://shut.com/b.xml")
		})
		web.mux.HandleFunc("shut.com/", func(rw http.ResponseWriter, r *http.Request) { n++; rw.WriteHeader(code) })
		f := newFetcher("test", 0, web)
		s := &Shop{Host: "shut.com", Country: "US"}
		if m := f.sitemap(context.Background(), s, seeded("x")("y")); n != 1 || len(m.links) != 0 {
			t.Errorf("%d: asked %d times", code, n)
		}
		if f.closed["shut.com"] == open {
			t.Errorf("%d: closed is %v", code, !open)
		}
	}
}
