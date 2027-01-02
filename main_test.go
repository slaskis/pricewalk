package main

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func loadMarket(id string) (*Config, error) {
	all, err := loadMarkets("config", id)
	if err != nil {
		return nil, err
	}
	return all[0], nil
}

func TestParsePrice(t *testing.T) {
	for in, want := range map[string]float64{
		"1299.00": 1299, "1,299.00": 1299, "1.299,00": 1299, "$12": 12, "1 299,50": 1299.5,
		"USD 7.5": 7.5, "1,299": 1299, "0.00": 0, "free": 0, "19.99": 19.99, "": 0,
	} {
		if got := parsePrice(in); got != want {
			t.Errorf("%q: got %v want %v", in, got, want)
		}
	}
}

func TestPackSize(t *testing.T) {
	for in, want := range map[string]string{
		"Senko 5in 10 Pack": "10pc", "Senko 5in 8pk": "8pc", "PowerPro Braid 20lb 150 yds": "150yd",
		"Ned Rig 1/4 oz": "0", "GCX Rod 9ft 2pc": "0", "Hooks 25 pcs": "25pc", "Laguna Rod 3 Pack": "3pc", "Worm 10pk (2 pack)": "0", "Medium rod 7'": "0",
	} {
		q, u := packSize(in, "", false)
		if got := fmt.Sprint(q) + u; got != want {
			t.Errorf("%q: got %s want %s", in, got, want)
		}
	}
}

func TestBareDecimals(t *testing.T) {
	for in, want := range map[string]string{
		"BRAIDS 3 CT .85 OZ": "0.0241kg", "Shrimp / .65 oz": "0.0184kg", "12 x .5 kg": "6kg", "8.5 oz": "0.241kg", "1.000 g": "1kg", "No.5 kg": "5kg",
	} {
		q, u := packSize(in, "", true)
		if got := fmt.Sprint(q) + u; got != want {
			t.Errorf("%q: got %s want %s", in, got, want)
		}
	}
}

func TestRobots(t *testing.T) {
	r := parseRobots("User-agent: GPTBot\nUser-agent: CCBot\nCrawl-delay: 10\nDisallow: /\n\nUser-agent: *\nDisallow: /cart\nDisallow: /*sort_by*\nDisallow: /private/\nAllow: /private/ok$\nCrawl-delay: 3\n", slug)
	for path, want := range map[string]bool{"/": true, "/cart": false, "/c?sort_by=x": false, "/private/a": false, "/private/ok": true, "/private/ok2": false} {
		if r.allowed(path) != want {
			t.Errorf("%s: want %v", path, want)
		}
	}
	if r.delay != 3*time.Second {
		t.Error(r.delay)
	}
}

func TestExtract(t *testing.T) {
	ld := func(s string) string { return `<script type="application/ld+json">` + s + `</script>` }
	single := `{"@type":"Product","name":"Reel &amp; Co","url":"https://x.com/a","offers":{"@type":"Offer","price":"19.99","priceCurrency":"USD","availability":"https://schema.org/OutOfStock"}}`
	other := strings.ReplaceAll(single, "/a", "/b")
	p := extract(ld(`{"@graph":[`+single+`]}`), "/a", nil)
	if p == nil || p.Name != "Reel & Co" || p.Offers[0].Price != 19.99 || !p.Offers[0].Out || p.Offers[0].Key != "single" {
		t.Fatalf("single: %+v", p)
	}
	if p := extract(ld(`[`+single+`,`+other+`]`), "/list", nil); p != nil {
		t.Errorf("a listing is not a product: %+v", p)
	}
	if p := extract(ld(`[`+other+`,`+single+`]`), "/a", nil); p == nil {
		t.Error("should pick the product whose URL is this page")
	}
	group := `{"@type":"ProductGroup","name":"Line","hasVariant":[{"@type":"Product","sku":"A","offers":{"price":10,"priceCurrency":"USD"}},{"@type":"Product","sku":"B","offers":{"price":20,"priceCurrency":"USD"}}]}`
	if p := extract(ld(group), "/g", nil); p == nil || len(p.Offers) != 2 || p.Offers[1].SKU != "B" || p.Offers[1].Price != 20 {
		t.Errorf("group: %+v", p)
	}
	sale := `{"@type":"Product","name":"Rod","offers":{"priceSpecification":[{"priceType":"https://schema.org/ListPrice","price":100},{"price":80,"priceCurrency":"USD"}]}}`
	if p := extract(ld(sale), "/s", nil); p == nil || p.Offers[0].Price != 80 {
		t.Errorf("sale: %+v", p)
	}
}

func indexFixture() (*Config, []*Product) {
	cfg := &Config{Region: Region{Countries: map[string]string{"US": "USD"}}, MinProducts: 2,
		Categories: []Category{{Name: "Rods", Weight: 1}, {Name: "Reels", Weight: 1}}}
	return cfg, []*Product{
		{Host: "s", Path: "/a", Category: "Rods", Country: "US", Variants: []Variant{{}}}, {Host: "s", Path: "/b", Category: "Rods", Country: "US", Variants: []Variant{{}}},
	}
}

func last(s Series) float64 { return s.Points[len(s.Points)-1].Value }

func TestIndexStaggeredObservations(t *testing.T) {
	// Both products rise 10%, seen on different days. The naive approach of
	// averaging only what was seen that day would chain to 121.
	cfg, ps := indexFixture()
	o := func(d, p string, v float64) Obs {
		return Obs{Date: "2026-01-" + d, ID: "s" + p + "#", Price: v, Currency: "USD"}
	}
	s, _ := buildIndex(cfg, ps, []Obs{o("01", "/a", 10), o("01", "/b", 500), o("02", "/a", 11), o("03", "/b", 550)}, "2026-01-03")
	if got := last(s[0]); got != 110 {
		t.Fatalf("got %v want 110", got)
	}
}

func TestIndexGuards(t *testing.T) {
	cfg, ps := indexFixture()
	ps = append(ps, &Product{Host: "s", Path: "/c", Category: "Rods", Country: "US", Variants: []Variant{{}}})
	o := func(d, p string, v, q float64) Obs {
		return Obs{Date: "2026-01-" + d, ID: "s" + p + "#", Price: v, Currency: "USD", Qty: q}
	}
	// A one-day glitch is ignored, and a newcomer does not move the index.
	s, _ := buildIndex(cfg, ps, []Obs{o("01", "/a", 10, 0), o("01", "/b", 10, 0), o("02", "/a", 1000, 0), o("02", "/c", 99, 0), o("03", "/a", 10, 0)}, "2026-01-04")
	for _, p := range s[0].Points {
		if p.Value != 100 {
			t.Errorf("glitch moved the index: %+v", p)
		}
	}
	// Ten in a pack becomes eight at the same price: that is +25% per piece.
	s, mv := buildIndex(cfg, ps, []Obs{o("01", "/a", 10, 10), o("01", "/b", 10, 10), o("02", "/a", 10, 8), o("02", "/b", 10, 8)}, "2026-01-04")
	if got := last(s[0]); got != 125 || len(mv) != 2 || mv[0].Pct != 25 {
		t.Errorf("shrinkflation: %v %+v", got, mv)
	}
	// One can becomes twelve at the same price: the size was read wrong before.
	s, mv = buildIndex(cfg, ps, []Obs{o("01", "/a", 10, 1), o("01", "/b", 10, 1), o("02", "/a", 10, 12), o("03", "/a", 10, 12), o("04", "/a", 11, 12)}, "2026-01-04")
	if got := last(s[0]); got != 104.88 || len(mv) != 1 || mv[0].Pct != 10 {
		t.Errorf("pack size read anew: %v %+v", got, mv)
	}
	// A real big jump counts once it is confirmed.
	s, _ = buildIndex(cfg, ps, []Obs{o("01", "/a", 10, 0), o("01", "/b", 10, 0), o("02", "/a", 40, 0), o("03", "/a", 40, 0)}, "2026-01-04")
	if got := last(s[0]); got != 200 {
		t.Errorf("confirmed jump: %v", got)
	}
}

// fakeWeb serves three shops, Common Crawl and the model API.
type fakeWeb struct {
	mux     *http.ServeMux
	mult    float64 // today's price level
	calls   map[string]int
	lookups atomic.Int64
	t       *testing.T
}

func (w *fakeWeb) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	r.Host = r.URL.Host
	w.mux.ServeHTTP(rec, r)
	res := rec.Result()
	res.Request = r
	return res, nil
}

func productHTML(kind string, i int, mult float64) string {
	price := float64(10+i) * mult
	switch kind {
	case "ld":
		return fmt.Sprintf(`<h1>Spinning Rod %d</h1><script type="application/ld+json">{"@type":"Product","name":"Spinning Rod %d","offers":{"price":"%.4f","priceCurrency":"USD"}}</script>`, i, i, price)
	case "meta":
		return fmt.Sprintf(`<meta property="og:title" content="Spinning Reel %d"><meta property="product:price:amount" content="%.4f"><meta property="product:price:currency" content="CAD">`, i, price)
	}
	return fmt.Sprintf(`<h1 class="t">Casting Rod %d</h1><s class="was">$999.00</s><b class="now">$%.4f</b>`, i, price)
}

func newFakeWeb(t *testing.T) *fakeWeb {
	w := &fakeWeb{mux: http.NewServeMux(), mult: 1, calls: map[string]int{}, t: t}
	for host, kind := range map[string]string{"ld.com": "ld", "meta.ca": "meta", "plain.com": "plain"} {
		w.mux.HandleFunc(host+"/robots.txt", func(rw http.ResponseWriter, r *http.Request) { io.WriteString(rw, "User-agent: *\nDisallow: /secret") })
		w.mux.HandleFunc(host+"/", func(rw http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" {
				http.NotFound(rw, r)
				return
			}
			io.WriteString(rw, `<a href="/c/things">All from $5</a> <a href="/secret/rods">x</a> <a href="https://elsewhere.com/rods">y</a>`)
		})
		w.mux.HandleFunc(host+"/secret/", func(http.ResponseWriter, *http.Request) { t.Error("ignored robots.txt") })
		w.mux.HandleFunc(host+"/c/things", func(rw http.ResponseWriter, r *http.Request) {
			for i := range 6 {
				fmt.Fprintf(rw, `<a class=p href="/p/item-%d?ref=c">Item $1</a>`, i)
			}
		})
		w.mux.HandleFunc(host+"/p/", func(rw http.ResponseWriter, r *http.Request) {
			var i int
			fmt.Sscanf(r.URL.Path, "/p/item-%d", &i)
			io.WriteString(rw, productHTML(kind, i, w.mult))
		})
	}
	w.mux.HandleFunc("404.com/", http.NotFound)
	w.mux.HandleFunc("closed.com/", func(rw http.ResponseWriter, r *http.Request) {
		w.calls["closed"]++
		if r.URL.Path == "/robots.txt" {
			http.NotFound(rw, r)
			return
		}
		rw.WriteHeader(403)
	})

	// Two snapshots; every price was 20% lower in the older one.
	var warc bytes.Buffer
	idx := map[string][]string{}
	for crawl, m := range map[string]float64{"CC-2": 0.9, "CC-1": 0.8} {
		for i := range 6 {
			off := warc.Len()
			z := gzip.NewWriter(&warc)
			io.WriteString(z, "WARC/1.0\r\nWARC-Type: response\r\n\r\nHTTP/1.1 200 OK\r\nX: y\r\n\r\n"+productHTML("ld", i, m)+"\r\n\r\n")
			z.Close()
			ts := map[string]string{"CC-2": "20260601000000", "CC-1": "20260101000000"}[crawl]
			j, _ := json.Marshal(map[string]string{"url": fmt.Sprintf("https://www.ld.com/p/item-%d", i), "status": "200",
				"filename": "x.warc.gz", "offset": fmt.Sprint(off), "length": fmt.Sprint(warc.Len() - off)})
			idx[crawl] = append(idx[crawl], fmt.Sprintf("com,ld)/p/item-%d %s %s", i, ts, j))
		}
	}
	w.mux.HandleFunc("index.commoncrawl.org/collinfo.json", func(rw http.ResponseWriter, r *http.Request) { io.WriteString(rw, `[{"id":"CC-2"},{"id":"CC-1"}]`) })
	// Bury our lines in a big sorted index, split over blocks of 4 lines.
	for c, ours := range idx {
		var lines []string
		for i := range 5000 {
			lines = append(lines, fmt.Sprintf("com,a%05d)/x 20260101000000 {}", i), fmt.Sprintf("net,z%05d)/x 20260101000000 {}", i))
		}
		lines = append(append(lines, ours...), "com,ld)/other 20260101000000 {}", "com,ld,shop)/p/item-1 20260101000000 {}")
		slices.Sort(lines)
		var cluster, cdx bytes.Buffer
		for block := range slices.Chunk(lines, 4) {
			off := cdx.Len()
			z := gzip.NewWriter(&cdx)
			io.WriteString(z, strings.Join(block, "\n")+"\n")
			z.Close()
			f := strings.Fields(block[0])
			fmt.Fprintf(&cluster, "%s %s\tcdx-00000.gz\t%d\t%d\t1\n", f[0], f[1], off, cdx.Len()-off)
		}
		for name, b := range map[string][]byte{"cluster.idx": cluster.Bytes(), "cdx-00000.gz": cdx.Bytes()} {
			w.mux.HandleFunc("data.commoncrawl.org/cc-index/collections/"+c+"/indexes/"+name, func(rw http.ResponseWriter, r *http.Request) {
				w.lookups.Add(1)
				http.ServeContent(rw, r, "", time.Time{}, bytes.NewReader(b))
			})
		}
	}
	w.mux.HandleFunc("data.commoncrawl.org/x.warc.gz", func(rw http.ResponseWriter, r *http.Request) {
		http.ServeContent(rw, r, "", time.Time{}, bytes.NewReader(warc.Bytes()))
	})

	w.mux.HandleFunc("llm.test/v1/messages", func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.calls["llm"]++
		reply := `Here you go: {"price_re": "class=\"now\">\\$([0-9.,]+)", "url_re": "^/p/"}`
		if bytes.Contains(b, []byte("web_search")) {
			if !bytes.Contains(b, []byte(`"assistant"`)) {
				io.WriteString(rw, `{"stop_reason":"pause_turn","content":[{"type":"server_tool_use","id":"1"}]}`)
				return
			}
			reply = `{"shops":[{"host":"plain.com","country":"US"},{"host":"127.0.0.1","country":"US"},{"host":"x.de","country":"DE"},{"host":"www.ld.com","country":"US"}]}`
		}
		json.NewEncoder(rw).Encode(map[string]any{"stop_reason": "end_turn", "content": []any{map[string]string{"type": "text", "text": reply}}})
	})
	return w
}

func TestEndToEnd(t *testing.T) {
	cfg, err := loadMarket("fishing-na")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Seeds = []Shop{{Host: "ld.com", Country: "US"}, {Host: "meta.ca", Country: "CA"}, {Host: "closed.com", Country: "US"}}
	cfg.DelaySeconds = 0
	web, dir := newFakeWeb(t), t.TempDir()
	day := func(today string) *Store {
		t.Helper()
		cfg.MinProducts, cfg.MinShops = 5, 1 // the fake shops are small and few
		st, err := openStore(dir, cfg, today)
		if err != nil {
			t.Fatal(err)
		}
		a := &App{cfg: cfg, st: st, f: newFetcher("test", 0, web), today: today, rng: seeded(today),
			llm: &LLM{url: "https://llm.test", key: "k", client: &http.Client{Transport: web}}}
		a.discover(context.Background())
		a.crawl(context.Background())
		if err := a.backfill(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		if err := st.save(); err != nil {
			t.Fatal(err)
		}
		return st
	}

	st := day("2026-12-01")
	count := map[string]int{}
	for _, p := range st.Products {
		count[p.Host+" "+p.Category]++
	}
	if count["ld.com Rods"] != 6 || count["meta.ca Reels"] != 6 || count["plain.com Rods"] != 6 || len(st.Products) != 18 {
		t.Fatalf("panel: %v", count)
	}
	calls := web.calls["llm"]
	web.mult = 1.1
	day("2026-12-02")
	if web.calls["llm"] != calls {
		t.Error("day two should not need the model")
	}
	day("2026-12-03")
	closed := web.calls["closed"]
	st = day("2026-12-04") // backfill of ld.com starts now that three days passed
	if web.calls["closed"] != closed {
		t.Error("still knocking on a closed door")
	}
	if len(st.Backfill) != 6 {
		t.Errorf("backfill: %v", st.Backfill)
	}

	obs, err := st.observations()
	if err != nil {
		t.Fatal(err)
	}
	if len(obs) != 18*2+12 {
		t.Errorf("%d observations", len(obs))
	}
	series, movers := buildIndex(cfg, st.Products, obs, "2026-12-04")
	for _, s := range series {
		if s.Region == "US" && s.Category == "Rods" {
			// 0.8 to 0.9 to 1.0 to 1.1, though plain.com only joins at 1.0.
			if got := last(s); math.Abs(got-137.5) > .1 {
				t.Errorf("US rods: %v %+v", got, s.Points)
			}
		}
		if s.Region == "CA" && s.Category == "" && math.Abs(last(s)-110) > .1 {
			t.Errorf("Canada: %+v", s.Points)
		}
	}
	if len(movers) != 15 {
		t.Errorf("%d movers", len(movers))
	}
}

func TestCLI(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "must not leak")
	fake := t.TempDir() + "/claude"
	os.WriteFile(fake, []byte(`#!/bin/sh
test -z "$ANTHROPIC_API_KEY" && test "$CLAUDE_CODE_OAUTH_TOKEN" = tok || { echo leaked >&2; exit 1; }
case "$*" in *"--tools WebSearch"*) echo '{"is_error":true,"result":"usage limit reached"}'; exit 1;; esac
test "$(cat)" = hello && echo '{"is_error":false,"result":"Sure: {\\"a\\": \\"b\\"}"}'
`), 0o755)
	l := &LLM{cli: fake, token: "tok"}
	got := map[string]string{}
	if err := l.ask(context.Background(), "m", "hello", 0, &got); err != nil || got["a"] != "b" {
		t.Fatal(got, err)
	}
	if err := l.ask(context.Background(), "m", "hello", 2, &got); err == nil || !strings.Contains(err.Error(), "usage limit") {
		t.Fatal(err)
	}
}

// These snippets follow the real pages of shops in the first market.
func TestRealShapes(t *testing.T) {
	// Angling Sports: barcodes with leading zeros are not valid JSON.
	p := extract(`<script type="application/ld+json">{"@type":"Product","name":"Legalis","brand":{"name":"Daiwa"},"offers":[
	{"@type":"Offer","gtin12": 043178604908,"price":119.99,"priceCurrency":"CAD","availability":"http://schema.org/OutOfStock","url":"https:\/\/a.ca\/products\/x?variant=11"},
	{"@type":"Offer","gtin12": 043178604915,"price":129.99,"priceCurrency":"CAD","url":"https:\/\/a.ca\/products\/x?variant=12"}]}</script>
	<script>window.x=1;
	var meta = {"product":{"id":1,"vendor":"Daiwa","variants":[{"id":11,"price":11999,"name":"Legalis - 1000D","public_title":"1000D","sku":"9"},{"id":12,"price":12999,"name":"Legalis - 2000D","public_title":"2000D","sku":""}]}};
	Shopify.currency = {"active":"CAD","rate":"1.0"};</script>`, "/products/x", nil)
	if p == nil || len(p.Offers) != 2 || p.Offers[1].Key != "12" || p.Offers[1].Label != "2000D" || p.Offers[1].GTIN != "00043178604915" || !p.Offers[0].Out {
		t.Fatalf("shopify: %+v", p)
	}
	// Fishing Tackle Store: tags say CAD, the page is priced in USD.
	p = extract(`<meta property="og:title" content="Hook"><meta property="og:price:amount" content="10.00"><meta property="og:price:currency" content="CAD">
	<script>Shopify.currency = {"active":"USD","rate":"0.71"};</script>`, "/products/y", nil)
	if p == nil || p.Offers[0].Currency != "USD" {
		t.Fatalf("currency: %+v", p)
	}
	// Tackle Warehouse: microdata, one table row per variant.
	p = extract(`<h1>Miravel</h1><div itemprop="brand" itemscope><meta itemprop="name" content="Shimano"></div>
	<tr
class="x"
itemprop="offers" itemscope><meta itemprop="price" content="55.99"><meta itemprop="priceCurrency" content="USD"><meta itemprop="sku" content="M1"><meta itemprop="gtin13" content="0840285500570"></tr>
	<tr itemprop="offers" itemscope><meta itemprop="price" content="59.99"><meta itemprop="sku" content="M2"></tr>`, "/m", nil)
	if p == nil || p.Brand != "Shimano" || len(p.Offers) != 2 || p.Offers[0].GTIN != "00840285500570" || p.Offers[1].Price != 59.99 {
		t.Fatalf("microdata: %+v", p)
	}
	// FishUSA: a product group whose variants differ in additionalProperty.
	p = extract(`<script type="application/ld+json">{"@type":"ProductGroup","name":"Big Game","hasVariant":[{"@type":"Product","name":"Big Game - Solar","sku":"1","mpn":"BGQS10C-81","color":"Solar",
	"additionalProperty":[{"name":"Test","value":"10 lb."}],"offers":{"price":11.99,"priceCurrency":"USD","url":"https://f.com/g/?sku=1"}}]}</script>`, "/g/", nil)
	if p == nil || p.Offers[0].Label != "Solar, 10 lb." || p.Offers[0].MPN != "BGQS10C-81" {
		t.Fatalf("group: %+v", p)
	}
}

func TestGroupsAndCompare(t *testing.T) {
	mk := func(host, country, cur, name string, vs ...Variant) *Product {
		return &Product{Host: host, Path: "/p", Name: name, Brand: "Daiwa", Country: country, Currency: cur, Category: "Reels", Variants: vs}
	}
	const g1, g2 = "00043178604908", "00043178604915"
	st := &Store{Matches: map[string][][2]string{"a/p|c/p": {{"1", "x"}, {"2", "y"}}}, Products: []*Product{
		mk("a", "US", "USD", "Legalis LT", Variant{Key: "1", GTIN: g1, Label: "1000"}, Variant{Key: "2", GTIN: g2, Label: "2000"}),
		mk("b", "CA", "CAD", "Daiwa Legalis", Variant{Key: "1", GTIN: g1, MPN: "LGLT-1000"}),
		// The model wrongly paired a's 2000 with y, whose barcode differs.
		mk("c", "US", "USD", "Legalis", Variant{Key: "x", MPN: "LGLT1000"}, Variant{Key: "y", GTIN: "00840285500570"}),
	}}
	var obs []Obs
	for i, p := range st.Products {
		for _, v := range p.Variants {
			obs = append(obs, Obs{Date: "2026-01-01", ID: p.VID(v), Price: float64(100 + i), Currency: p.Currency})
		}
	}
	obs = append(obs, Obs{Date: "2026-01-05", ID: "a/p#1", Price: 90, Currency: "USD"})
	c := buildCompare(&Config{}, st, obs, "2026-01-05")
	if len(c.Items) != 1 || c.Items[0].Shops != 3 || len(c.Items[0].Rows) != 3 || len(c.Items[0].Rows[0].Offers) != 3 {
		t.Fatalf("%+v", c.Items)
	}
	if o := c.Items[0].Rows[0].Offers[0]; o.Price != 90 || o.Was != 100 || o.Since != "2026-01-05" {
		t.Errorf("%+v", o)
	}
}

func TestVariantsShareOneVote(t *testing.T) {
	cfg, _ := indexFixture()
	many := &Product{Host: "s", Path: "/line", Category: "Rods", Country: "US"}
	var obs []Obs
	for i := range 10 {
		v := Variant{Key: fmt.Sprint(i)}
		many.Variants = append(many.Variants, v)
		obs = append(obs, Obs{Date: "2026-01-01", ID: many.VID(v), Price: 10, Currency: "USD"}, Obs{Date: "2026-01-02", ID: many.VID(v), Price: 20, Currency: "USD"})
	}
	one := &Product{Host: "s", Path: "/rod", Category: "Rods", Country: "US", Variants: []Variant{{}}}
	obs = append(obs, Obs{Date: "2026-01-01", ID: "s/rod#", Price: 10, Currency: "USD"}, Obs{Date: "2026-01-02", ID: "s/rod#", Price: 5, Currency: "USD"})
	slices.SortStableFunc(obs, func(a, b Obs) int { return strings.Compare(a.Date, b.Date) })
	if s, _ := buildIndex(cfg, []*Product{many, one}, obs, "2026-01-02"); last(s[0]) != 100 {
		t.Errorf("one doubled, one halved: got %v", last(s[0]))
	}
}

func TestLexicon(t *testing.T) {
	l := newLexicon()
	for _, n := range []string{"Daiwa Legalis LT Spinning Reel", "Shimano Sedona FJ Spinning Reel", "Okuma Convector Trolling Reel", "Penn Battle Spinning Reel"} {
		l.add(&Product{Host: "a", Name: n})
	}
	if s := l.score("b", "/products/daiwa-legalis-lt-spinning-reels"); s < similar {
		t.Error("should look alike", s)
	}
	if s := l.score("b", "/collections/spinning-reel"); s >= similar {
		t.Error("a listing is not a product", s)
	}
	if s := l.score("a", "/products/daiwa-legalis-lt-spinning-reel"); s != 0 {
		t.Error("own shop does not count", s)
	}
}

func TestShopifyBarcodes(t *testing.T) {
	body := `<script>window.x = {"variants":[{"id":"11","sku":"A"}]}; Shopify.currency = {"active":"CAD","rate":"1.0"};
var meta = {"product":{"vendor":"Ugly","variants":[{"id":11,"price":5999,"name":"Ice Combo - 28M","public_title":"28M","sku":"A"},{"id":12,"price":6999,"name":"Ice Combo - 30M","public_title":"30M","sku":"B"}]}};
</script><script type="application/json">{"variants":[{"id":11,"barcode":"043388501257"},{"id":12,"barcode":"not a code"}]}</script>`
	p := extract(body, "/products/x", nil)
	if p == nil || len(p.Offers) != 2 {
		t.Fatalf("%+v", p)
	}
	if o := p.Offers[0]; o.GTIN != "00043388501257" || o.Price != 59.99 || o.Currency != "CAD" || o.Label != "28M" {
		t.Errorf("%+v", o)
	}
	if p.Offers[1].GTIN != "" {
		t.Error("bad barcode kept")
	}
	if q, u := packSize("Ice Combo", "28M", false); q != 0 {
		t.Errorf("28M is a rod power, got %v %s", q, u)
	}
}

func TestCondition(t *testing.T) {
	for _, c := range []struct{ label, name, path, schema, want string }{
		{"Pre-Owned", "Mario Kart 8", "/products/mk8", "https://schema.org/NewCondition", "used"},
		{"New", "Mario Kart 8 (Used)", "/products/mk8", "https://schema.org/UsedCondition", ""},
		{"", "Mario Kart 8", "/used-games/mk8", "", "used"},
		{"", "Mario Kart 8", "/mk8", "https://schema.org/UsedCondition", "used"},
		{"Certified Refurbished", "PS5", "/ps5", "", "refurbished"},
		{"", "New Super Mario Bros", "/x", "", ""},
		{"New Penny", "Worm", "/x", "", ""},
		{"", "Loose Strand Flash", "/x", "", ""},
	} {
		if got := condition(c.label, c.name, c.path, c.schema); got != c.want {
			t.Errorf("%+v: got %q", c, got)
		}
	}
}

func TestGamesMatching(t *testing.T) {
	cfg, err := loadMarket("games-na")
	if err != nil {
		t.Fatal(err)
	}
	const code = "00045496590420"
	page := func(host, name string, vs ...Variant) *Product {
		return &Product{Host: host, Path: "/p", Name: name, Variants: vs}
	}
	st := &Store{Products: []*Product{
		page("a", "Mario Kart 8", Variant{Key: "new", GTIN: code}, Variant{Key: "old", GTIN: code, Cond: "used"}),
		page("b", "Mario Kart 8", Variant{Key: "new", GTIN: code}),
		page("c", "Mario Kart 8 used", Variant{Key: "old", GTIN: code, Cond: "used"}),
		page("d", "Hades - PS5", Variant{Key: "1"}),
		page("e", "Hades PlayStation 5", Variant{Key: "1"}),
		page("f", "Hades PS4", Variant{Key: "1"}),
		page("g", "Hades Deluxe - PS5", Variant{Key: "1"}),
	}, Matches: map[string][][2]string{"d/p|e/p": {{"1", "1"}}, "d/p|f/p": {{"1", "1"}}, "e/p|g/p": {{"1", "1"}}}}
	var got []string
	for _, g := range groups(cfg, st) {
		s := ""
		for _, r := range g {
			s += r.p.Host + r.v.Cond + " "
		}
		got = append(got, strings.TrimSpace(s))
	}
	if want := "a b|aused cused|d e|f|g"; strings.Join(got, "|") != want {
		t.Errorf("got %v want %s", got, want)
	}
	for name, want := range map[string]string{"Hades - Nintendo Switch": "Switch", "DualSense Controller PS5": "Accessories",
		"PlayStation 5 Slim Console": "Consoles", "Halo Infinite (Xbox Series X)": "Xbox"} {
		if got := cfg.classify(name, ""); got != want {
			t.Errorf("%s: %s", name, got)
		}
		if cfg.exclude.MatchString(name) {
			t.Errorf("%s excluded", name)
		}
	}
	for _, name := range []string{"Zelda - N64", "Halo 3 Xbox 360", "$50 eShop Gift Card", "God of War PS2", "Nintendo 3DS XL"} {
		if !cfg.exclude.MatchString(name) {
			t.Errorf("%s should be left out", name)
		}
	}
	l := newLexicon()
	l.add(page("a", "Hades"))
	if l.score("b", "hades") < similar || l.score("a", "hades") != 0 {
		t.Error("one-word title not found")
	}
	// A used offer must not take over the new one that has the same barcode.
	p := page("a", "X", Variant{Key: "1", GTIN: code})
	if p.find(Offer{Variant: Variant{Key: "2", GTIN: code, Cond: "used"}}, true) != nil {
		t.Error("used offer recorded as new")
	}
}

func TestListingIsNotAProduct(t *testing.T) {
	item := func(name string) string {
		return `<div itemscope itemtype="https://schema.org/Product"><div itemprop="offers" itemscope itemtype="https://schema.org/Offer"><meta itemprop="name" content="` + name + `"><meta itemprop="price" content="9.99"></div></div>`
	}
	shelf := "<h1>XBOX One</h1>" + item("Grand Theft Auto V") + item("Scuf Valor Pro Controller") + item("Hogwarts Legacy")
	if p := extract(shelf, "/category/xbox-one", nil); p != nil {
		t.Errorf("category page read as a product: %+v", p)
	}
	hook := "<h1>Gamakatsu Bead Hook</h1>" + item("Gamakatsu Bead Hook 1") + item("Gamakatsu Bead Hook 2") + item("Related Thing Entirely")
	if p := extract(hook, "/hook", nil); p == nil || len(p.Offers) != 3 {
		t.Errorf("real variants lost: %+v", p)
	}
}

func TestIgnoredWords(t *testing.T) {
	l := newLexicon("nintendo", "switch")
	l.add(&Product{Host: "a", Name: "Hades - Nintendo Switch"})
	l.add(&Product{Host: "a", Name: "Mario Kart 8 - Nintendo Switch"})
	if s := l.score("b", "/products/zelda-nintendo-switch"); s != 0 {
		t.Errorf("platform alone scored %v", s)
	}
	if s := l.score("b", "/products/hades-nintendo-switch"); s < similar {
		t.Errorf("hades scored %v", s)
	}
}

func TestDoubtfulBarcode(t *testing.T) {
	cfg, err := loadMarket("games-na")
	if err != nil {
		t.Fatal(err)
	}
	v := []Variant{{Key: "1", GTIN: "00045496590420"}}
	st := &Store{FX: FX{Rates: map[string]float64{"USD": 1, "CAD": 1.4}}, last: map[string][2]Obs{
		"a/p#1": {{}, {Price: 120, Currency: "CAD"}}, "b/p#1": {{}, {Price: 55, Currency: "USD"}}, "c/p#1": {{}, {Price: 80, Currency: "CAD"}}},
		Products: []*Product{{Host: "a", Path: "/p", Name: "Fate Limited Edition PS5", Variants: v},
			{Host: "b", Path: "/p", Name: "Fate PS5", Variants: v}, {Host: "c", Path: "/p", Name: "Fate PlayStation 5", Variants: v}}}
	if g := groups(cfg, st); len(g) != 2 {
		t.Errorf("%d groups, want the limited edition alone", len(g))
	}
	// A three-pack with the single's barcode, then a shop that just omits "10 pk".
	name := func(host, n string, o Obs) {
		st.Products = append(st.Products, &Product{Host: host, Path: "/p", Name: n, Variants: v})
		st.last[host+"/p#1"] = [2]Obs{{}, o}
	}
	st.Products = nil
	name("a", "Laguna Rod", Obs{Price: 40, Currency: "CAD"})
	name("b", "Laguna Rod 3 Pack", Obs{Price: 100, Currency: "USD", Qty: 3, Unit: "pc"})
	if g := groups(cfg, st); len(g) != 2 {
		t.Error("three-pack matched to a single")
	}
	st.Products = nil
	name("a", "Worm", Obs{Price: 8.4, Currency: "CAD"})
	name("b", "Worm 10 pk", Obs{Price: 6, Currency: "USD", Qty: 10, Unit: "pc"})
	if g := groups(cfg, st); len(g) != 1 {
		t.Error("same pack at the same price should match")
	}
}

func TestSearchDB(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	c := Compare{Topic: "it's games", FX: FX{Rates: map[string]float64{"USD": 1, "CAD": 1.5}},
		Shops: []cShop{{"a.com", "US", "USD"}, {"b.ca", "CA", "CAD"}},
		Items: []cItem{{Name: "Pokémon '); drop table offer;--", Brand: "Nintendo", Category: "Switch", Shops: 2, Rows: []cRow{
			{Label: "Blue", Offers: []cOffer{{Shop: 0, Path: "/x", Price: 10, vid: "a"}, {Shop: 1, Path: "/y", Price: 30, vid: "b"}}},
			{Label: "Blue", Cond: "used", Offers: []cOffer{{Shop: 0, Path: "/z", Price: 5, vid: "c"}}}}}}}
	dir := t.TempDir()
	if err := writeSearch(dir, c, []Obs{{Date: "2025-01-01", ID: "a", Price: 9, Src: "cc"}, {Date: "2026-01-01", ID: "a", Price: 10}, {Date: "2026-01-01", ID: "zz", Price: 1}}); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("sqlite3", dir+"/search.db", `select count(*), min(eur), group_concat(distinct cond) from offer where id in (select rowid from fts where fts match '"pokemon"* "blu"*');
select gap, shops from item; select count(*), sum(old) from price; select topic from meta`).CombinedOutput()
	if want := "3|5.0|new,used\n100.0|2\n2|1\nit's games\n"; err != nil || string(out) != want {
		t.Errorf("got %s want %s (%v)", out, want, err)
	}
}

func TestDataset(t *testing.T) {
	cfg, err := loadMarket("fishing-na")
	if err != nil {
		t.Fatal(err)
	}
	v := []Variant{{Key: "1", Label: `7'0", "blue"`, GTIN: "00043178228289"}}
	a, b := &Product{Host: "a.com", Path: "/x", Name: "Rod, long", Category: "Rods", Currency: "USD", Variants: v}, &Product{Host: "b.ca", Path: "/y", Name: "Rod", Category: "Rods", Currency: "CAD", Variants: v, Retired: "2026-01-02"}
	junk := &Product{Host: "b.ca", Path: "/mug", Category: excluded, Variants: v}
	st := &Store{Products: []*Product{a, b, junk}, last: map[string][2]Obs{}}
	obs := []Obs{{Date: "2025-01-01", ID: a.VID(v[0]), Price: 9.5, Src: "cc"}, {Date: "2026-01-01", ID: b.VID(v[0]), Price: 12, Qty: 3, Unit: "pc", Out: true}, {Date: "2026-01-01", ID: junk.VID(v[0]), Price: 1}}
	dir := t.TempDir()
	if err := writeDataset(dir, "m", "2026-01-02", cfg, st, obs, []Series{{Region: "ALL", Points: []Point{{Date: "2026-01-01", Value: 100, N: 5}}}}, []Series{{Region: "ALL", Points: []Point{{Date: "2026-01-01", Value: 100, N: 5}}}}); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(dir + "/openpriceindex-m.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	got := map[string][][]string{}
	for _, f := range z.File {
		if strings.HasSuffix(f.Name, ".csv") {
			r, _ := f.Open()
			if got[f.Name], err = csv.NewReader(r).ReadAll(); err != nil {
				t.Fatal(f.Name, err)
			}
		}
	}
	o, p := got["offers.csv"], got["prices.csv"]
	if len(o) != 3 || o[1][8] != v[0].Label || o[1][12] != "09.2.2.1" || o[1][15] != "true" || o[2][15] != "false" {
		t.Errorf("offers: %q", o)
	}
	if len(p) != 3 || p[1][0] != o[1][0] || p[1][6] != "commoncrawl" || p[2][3] != "3" || p[2][5] != "false" {
		t.Errorf("prices: %q", p)
	}
	if i := got["index.csv"]; len(i) != 2 || i[1][2] != "ALL" || i[1][3] != "09.2.2.1" {
		t.Errorf("index: %q", i)
	}
}

func TestEurope(t *testing.T) {
	for in, want := range map[string]float64{"149.000": 149, "148.995": 148.995, "0.995": 0.995, "1 299:-": 1299, "1\u202f299,00 kr": 1299, "£1,299.00": 1299, "19,99 €": 19.99} {
		if got := parsePrice(in); got != want {
			t.Errorf("%q: got %v want %v", in, got, want)
		}
	}
	rule := &Rule{PriceRe: `<b>([^<]+)</b>`, URLRe: `^/p/`}
	if p := extract(`<h1>Rulle</h1><b>1.290 kr</b>`, "/p/1", rule); p == nil || p.Offers[0].Price != 1290 {
		t.Errorf("a price for people: %+v", p)
	}
	for in, want := range map[string]string{"Hundfoder 12 kg": "12kg", "Futter 12x400g": "4.8kg", "Kibble 13.6 kg (30 lb)": "13.6kg", "Kibble 30-lb bag": "13.6078kg", "Spot-on for dogs 10-20 kg, 3 pack": "0",
		"Shampoo 250ml": "0.25l", "Kauknochen 5 Stück": "5pc", "Tuggben 10-pack": "10pc", "Snacks 12er Pack": "12pc", "Our 21st toy": "0", "Food 2 kg or 4 kg": "0", "Schlauch 1,5 l": "1.5l", "Pouches 85g x 12": "1.02kg", "Oralade 500ml (6Pack)": "0"} {
		q, u := packSize(in, "", true)
		if got := fmt.Sprint(q) + u; got != want {
			t.Errorf("%q: got %s want %s", in, got, want)
		}
	}
	if q, u := packSize("Flätlina 0,15 mm 300 m", "", false); q != 300 || u != "m" {
		t.Error(q, u)
	}
	for in, want := range map[string]string{"Generalüberholt": "refurbished", "Begagnad": "used", "Gebraucht": "used", "B-Ware": "open box", "Neu": ""} {
		if got := condition(in, "X", "/x", ""); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
	for _, c := range [][3]string{
		{"fishing-eu", "Shimano Stradic Stationärrolle", "Reels"}, {"fishing-eu", "Abu Garcia Haspelrulle", "Reels"}, {"fishing-eu", "Westin Spinnspö 8'", "Rods"}, {"fishing-eu", "Savage Gear Spinnrute", "Rods"},
		{"fishing-eu", "Berkley Flätlina", "Line"}, {"fishing-eu", "Daiwa Geflochtene Schnur", "Line"}, {"fishing-eu", "Gummifisch 10cm", "Lures"}, {"fishing-eu", "Rapala Wobbler", "Lures"},
		{"fishing-eu", "Owner Einzelhaken", "Terminal tackle"}, {"pets-eu", "Hundbädd Grå", "Gear"}, {"pets-eu", "Purina Katzenstreu", "Cat litter"}, {"pets-eu", "Hundfoder Lax", "Dog food"}, {"pets-eu", "Katzenfutter Huhn", "Cat food"},
		{"pets-eu", "Hundgodis Kyckling", "Treats"}, {"pets-na", "Dog Collar Red", "Gear"}, {"appliances-eu", "Bosch Wasserkocher", "Coffee and tea"}, {"appliances-eu", "Moccamaster Kaffebryggare", "Coffee and tea"},
		{"appliances-eu", "Dyson Skaftdammsugare", "Vacuum cleaners"}, {"appliances-eu", "Philips Bügeleisen", "Irons and fans"}, {"appliances-na", "Ninja Air Fryer", "Food preparation"}, {"appliances-na", "Cuisinart Waffle Iron", "Food preparation"},
		{"games-eu", "PlayStation 5 Slim Konsole", "Consoles"}, {"games-eu", "Nintendo Switch Handkontroll", "Accessories"},
	} {
		cfg, err := loadMarket(c[0])
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.classify(c[1], ""); got != c[2] {
			t.Errorf("%s %s: got %s want %s", c[0], c[1], got, c[2])
		}
		if cfg.exclude != nil && cfg.exclude.MatchString(fold(c[1])) {
			t.Errorf("%s: excluded", c[1])
		}
	}
	for path, want := range map[string]bool{"/varukorg": true, "/kundtjanst/": true, "/bag-for-rods": false, "/products/bag": true, "/konto": true, "/kontakt.html": true} {
		if got := boringRe.MatchString(path); got != want {
			t.Errorf("%s: boring %v", path, got)
		}
	}
	for _, body := range []string{"199 kr", "199:-", "19,99 €", "£5", "$5", "19 EUR"} {
		if !moneyRe.MatchString(body) {
			t.Error("no price seen in", body)
		}
	}
}

func TestMarkets(t *testing.T) {
	all, err := loadMarkets("config", "")
	if err != nil {
		t.Fatal(err)
	}
	coicopRe := regexp.MustCompile(`^\d{2}(\.\d+){1,3}$`)
	validVAT := map[string]bool{"": true, "food": true, "petfood": true}
	for code, info := range countries {
		if info.Name == "" || len(info.Currency) != 3 || info.Language == "" || strings.TrimSpace(info.Locales) == "" {
			t.Errorf("country %s is incomplete: %+v", code, info)
		}
		for _, tok := range strings.Fields(info.Locales) {
			if !strings.Contains(locales, " "+tok+" ") {
				t.Errorf("country %s locale %q missing from fetch.go locales", code, tok)
			}
		}
		for kind, steps := range info.VAT {
			if !validVAT[kind] {
				t.Errorf("country %s: unknown VAT kind %q", code, kind)
			}
			prev := ""
			for i, s := range steps {
				if s.Pct < 0 || s.Pct > 50 {
					t.Errorf("country %s %q: odd VAT rate %v", code, kind, s.Pct)
				}
				if s.From != "" {
					if _, err := time.Parse(time.DateOnly, s.From); err != nil {
						t.Errorf("country %s %q: bad date %q", code, kind, s.From)
					}
				}
				if i > 0 && s.From <= prev {
					t.Errorf("country %s %q: VAT steps out of order (%q after %q)", code, kind, s.From, prev)
				}
				prev = s.From
			}
		}
	}
	for _, c := range all {
		if c.title() == ", " || c.Topic == "" || c.Tax == "" || !coicopRe.MatchString(c.Coicop) || c.TargetShops <= 0 || len(c.Countries) == 0 || len(c.Categories) == 0 {
			t.Errorf("%s is incomplete: %+v", c.Market, c.Region)
		}
		for country, cur := range c.Countries {
			info, ok := countries[country]
			if !ok {
				t.Errorf("%s: unknown country %s", c.Market, country)
				continue
			}
			if cur != info.Currency {
				t.Errorf("%s: %s currency %s != %s", c.Market, country, cur, info.Currency)
			}
			if c.Tax == "including VAT" && info.VAT[""] == nil {
				t.Errorf("%s: %s lacks standard VAT rate", c.Market, country)
			}
			if c.Tax == "before tax" && info.VAT != nil {
				t.Errorf("%s: %s has VAT rates in a before-tax region", c.Market, country)
			}
		}
		seenCat := map[string]bool{}
		for _, k := range c.Categories {
			if k.Name == "" || k.Weight <= 0 || k.Match == "" {
				t.Errorf("%s: incomplete category %+v", c.Market, k)
			}
			if seenCat[k.Name] {
				t.Errorf("%s: duplicate category %q", c.Market, k.Name)
			}
			seenCat[k.Name] = true
			if k.Coicop != "" && !coicopRe.MatchString(k.Coicop) {
				t.Errorf("%s %s: bad coicop %q", c.Market, k.Name, k.Coicop)
			}
			if !validVAT[k.VAT] {
				t.Errorf("%s %s: unknown VAT kind %q", c.Market, k.Name, k.VAT)
			}
		}
		for _, s := range c.Seeds {
			if !hostRe.MatchString(s.Host) || c.Countries[s.Country] == "" {
				t.Errorf("%s: bad seed %+v", c.Market, s)
			}
		}
	}
}

func TestRegionsAndFold(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/regions.json", []byte(`{"eu":{"name":"Europe","countries":["DE","SE"],"tax":"including VAT","target_shops":20}}`), 0o644)
	os.WriteFile(dir+"/tea.json", []byte(`{"name":"Tea","topic":"tea","coicop":"01.2.3","regions":{"eu":{"target_shops":12}},"categories":[{"name":"Green","weight":1,"match":"green"}]}`), 0o644)
	all, err := loadMarkets(dir, "")
	if err != nil || len(all) != 1 {
		t.Fatalf("loadMarkets: %v (%d)", err, len(all))
	}
	if r := all[0].Region; r.Name != "Europe" || r.Tax != "including VAT" || r.TargetShops != 12 || r.Countries["DE"] != "EUR" || r.Countries["SE"] != "SEK" {
		t.Errorf("merged region: %+v", r)
	}
	// Unknown country code in a region list must fail cleanly.
	bad := t.TempDir()
	os.WriteFile(bad+"/regions.json", []byte(`{"xx":{"name":"Nowhere","countries":["ZZ"],"tax":"before tax","target_shops":5}}`), 0o644)
	if _, err := loadMarkets(bad, ""); err == nil {
		t.Error("expected error for unknown country ZZ")
	}
	if got := fold("Café crème, garçon, cœur, Łódź, Štěpán"); got != "Cafe creme, garcon, coeur, Lodz, Stepan" {
		t.Errorf("fold: %q", got)
	}
	if got := joinList([]string{"Asia-Pacific", "Europe", "North America"}); got != "Asia-Pacific, Europe and North America" {
		t.Errorf("joinList: %q", got)
	}
	parts := []*App{
		{cfg: &Config{Region: Region{Name: "Asia-Pacific", Tax: "including GST"}}},
		{cfg: &Config{Region: Region{Name: "Europe", Tax: "including VAT"}}},
		{cfg: &Config{Region: Region{Name: "North America", Tax: "before tax"}}},
	}
	if got := worldTax(parts); got != "as each shop lists them: including GST in Asia-Pacific, with VAT in Europe, before tax in North America" {
		t.Errorf("worldTax: %q", got)
	}
}

// Two markets that follow the same shop must not visit it at the same time, and
// must both leave when it turns one of them away.
func TestSharedShop(t *testing.T) {
	cfg, err := loadMarket("fishing-na")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Seeds = []Shop{{Host: "ld.com", Country: "US"}, {Host: "closed.com", Country: "US"}}
	web := newFakeWeb(t)
	f := newFetcher("test", 0, web)
	var apps []*App
	for range 3 {
		st, err := openStore(t.TempDir(), cfg, "2026-12-01")
		if err != nil {
			t.Fatal(err)
		}
		apps = append(apps, &App{cfg: cfg, st: st, f: f, today: "2026-12-01", rng: seeded("x")})
	}
	for _, a := range apps {
		together([]*App{a}, time.Minute, (*App).crawl)
	}
	if web.calls["closed"] != 2 { // robots.txt and one page
		t.Errorf("knocked %d times", web.calls["closed"])
	}
	for _, a := range apps {
		if len(a.st.Products) != 6 || a.st.Shops[1].Refusals != 1 {
			t.Errorf("%d products, %d refusals", len(a.st.Products), a.st.Shops[1].Refusals)
		}
	}
}

func BenchmarkLexicon(b *testing.B) {
	l := newLexicon()
	for i := range 16000 {
		l.add(&Product{Host: fmt.Sprint(i % 20), Name: fmt.Sprintf("Brand%d Model%d Spinning Reel Size %d", i%200, i%5000, i%40)})
	}
	for b.Loop() {
		l.score("x", "/products/brand7-model1207-spinning-reel-size-3")
	}
}

func TestForeign(t *testing.T) {
	for in, want := range map[string]bool{"DE /en/product/1": true, "DE /produkt/1": false, "SE /se/x": false, "SE /no/x": true, "SE /sv-se/x": false, "CA /en-us/x": true,
		"CA /en-ca/x": false, "CA /fr/x": true, "US /products/x": false, "US /co-op/x": false, "GB /uk": false, "GB /en-uk/x": false, "GB /tv/x": false,
		"AT /at/x": false, "AT /de-at/x": false, "AT /at-de/x": false, "AT /de/x": false, "AT /de-de/x": true, "AT /en/x": true,
		"IE /ie/x": false, "IE /en-ie/x": false, "IE /en-gb/x": true, "IE /de/x": true} {
		if got := foreign(in[:2], in[3:]); got != want {
			t.Errorf("%s: %v", in, got)
		}
	}
	if bareHost("www.kjell.com:443") != "kjell.com" {
		t.Error("a port is not another shop")
	}
}

func TestSortProducts(t *testing.T) {
	cfg, err := loadMarket("games-eu")
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/messages", func(rw http.ResponseWriter, r *http.Request) {
		asked++
		json.NewEncoder(rw).Encode(map[string]any{"stop_reason": "end_turn", "content": []any{map[string]string{"type": "text", "text": `{"0":"` + excluded + `","1":"Switch","2":"Nonsense"}`}}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	st := &Store{Products: []*Product{{Name: "Arbeitshandschuhe", Category: "Accessories", New: true}, {Name: "Mario", Category: unsorted, New: true},
		{Name: "Odd", Category: "Xbox", New: true}, {Name: "Known", Category: "Xbox"}}}
	a := &App{cfg: cfg, st: st, today: "2026-12-26", llm: &LLM{url: srv.URL, key: "k", client: srv.Client()}}
	a.sortProducts(context.Background())
	p := st.Products
	if asked != 1 || p[0].Retired == "" || p[1].Category != "Switch" || p[1].New || !p[2].New || p[2].Category != "Xbox" || p[3].Category != "Xbox" {
		t.Errorf("%d %+v %+v %+v", asked, p[0], p[1], p[2])
	}
}

func TestNewTopics(t *testing.T) {
	for _, c := range [][3]string{
		{"tools-eu", "Bosch GSR 18V-55 Akku-Bohrschrauber", "Drills and drivers"}, {"tools-eu", "Makita Skruvdragare DDF484Z", "Drills and drivers"}, {"tools-eu", "DeWalt Cirkelzaag DCS570N", "Saws"},
		{"tools-eu", "Milwaukee Vinkelsliber M18", "Sanders and grinders"}, {"tools-na", "DEWALT 20V MAX Circular Saw", "Saws"}, {"tools-na", "Makita 18V LXT Battery", "Batteries and chargers"},
		{"tools-eu", "Makita Stikksag DJV182Z", "Saws"}, {"audio-eu", "Sony WH-1000XM5 Kopfhörer", "Headphones"}, {"audio-eu", "JBL Bluetooth-høyttaler Flip 6", "Wireless speakers"}, {"audio-na", "Sennheiser HD 600 Headphones", "Headphones"},
		{"audio-eu", "Sonos Beam Soundbar", "Soundbars"}, {"audio-na", "KEF LS50 Meta Bookshelf Speakers", "Hi-fi speakers"}, {"toys-eu", "LEGO City Politistation", "Building sets"}, {"toys-eu", "Ravensburger Puslespill 1000", "Puzzles"},
		{"toys-eu", "Ticket to Ride Bordspel", "Board games"}, {"toys-na", "Jellycat Bashful Bunny", "Dolls and soft toys"}, {"coffee-eu", "Zoégas Skånerost Kaffebönor 450g", "Beans and ground"}, {"coffee-eu", "Lavazza Koffiebonen 1 kg", "Beans and ground"},
		{"coffee-na", "Ethiopia Yirgacheffe Whole Bean Coffee 12 oz", "Beans and ground"}, {"coffee-eu", "Espresso Kapseln 10 Stück", "Capsules"},
		{"fishing-eu", "Abu Garcia Haspelsnelle", "Reels"}, {"fishing-eu", "Shimano Werphengel", "Rods"}, {"pets-eu", "Hundeseng Grå", "Gear"}, {"pets-eu", "Kattenbakvulling 20 l", "Cat litter"}, {"pets-eu", "Hondenvoer Kip 12 kg", "Dog food"},
		{"appliances-eu", "Philips Stofzuiger", "Vacuum cleaners"}, {"appliances-eu", "Moccamaster Kaffetrakter", "Coffee and tea"}, {"appliances-eu", "Bodum Vannkoker", "Coffee and tea"},
	} {
		cfg, err := loadMarket(c[0])
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.classify(c[1], ""); got != c[2] {
			t.Errorf("%s %s: got %s want %s", c[0], c[1], got, c[2])
		}
		if cfg.exclude != nil && cfg.exclude.MatchString(fold(c[1])) {
			t.Errorf("%s %s: excluded", c[0], c[1])
		}
	}
	if q, u := packSize("Espresso 10 Kapseln", "", true); q != 10 || u != "pc" {
		t.Error(q, u)
	}
	if !foreign("NO", "/sv/x") || foreign("NO", "/no/x") || !foreign("NL", "/en/x") || foreign("DK", "/da/x") {
		t.Error("languages")
	}
}

func TestAuditFinds(t *testing.T) {
	if priceIn("1.299", "SEK") != 1299 || priceIn("148.995", "USD") != 148.995 || priceIn("149.000", "EUR") != 149 {
		t.Error("three decimals")
	}
	p := extract(`<h1>Espressomaskin</h1><b>1&#160;299,-</b>`, "/p/1", &Rule{PriceRe: `<b>([^<]+)</b>`, URLRe: `^/p/`})
	if p == nil || p.Offers[0].Price != 1299 {
		t.Errorf("%+v", p)
	}
	if p := extract(`<h1>Rolle</h1><b>1.299,- €</b>`, "/p/1", &Rule{PriceRe: `<b>([^<]+)</b>`, URLRe: `^/p/`}); p == nil || p.Offers[0].Price != 1299 {
		t.Errorf("%+v", p)
	}
	for in, want := range map[string]float64{"Ethiopia Danche - 250g": .25, "1.000 g / Hele Bønner": 1, "Food 10 kg - 20 kg": 0, "For 10-20 kg": 0} {
		if q, _ := packSize(in, "", true); q != want {
			t.Errorf("%s: %v", in, q)
		}
	}
	cfg, err := loadMarket("audio-eu")
	if err != nil {
		t.Fatal(err)
	}
	st, err := openStore(t.TempDir(), cfg, "2026-12-27")
	if err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: cfg, st: st, today: "2026-12-27"}
	for host, k := range map[string]float64{"net.example": 1.2, "gross.example": 1} {
		st.addShop(cfg, host, "GB", a.today)
		for i := range 30 {
			p := &Product{Host: host, Path: fmt.Sprint("/", i), Currency: "GBP", Variants: []Variant{{Key: "single"}}}
			st.Products = append(st.Products, p)
			st.observe(Obs{Date: a.today, ID: p.VID(p.Variants[0]), Price: math.Round(float64(99+i*10)/k*100) / 100, Currency: "GBP"})
		}
	}
	a.markNetShops()
	for _, s := range st.Shops {
		if s.Net != (s.Host == "net.example") {
			t.Errorf("%s: %v", s.Host, s.Net)
		}
	}
}

func TestTax(t *testing.T) {
	for _, c := range []struct {
		country, kind, date string
		want                float64
	}{{"SE", "", "2026-12-27", 25}, {"SE", "food", "2026-03-31", 12}, {"SE", "food", "2026-04-01", 6}, {"DK", "food", "2026-12-27", 25}, {"GB", "food", "2026-12-27", 0},
		{"DE", "petfood", "2026-12-27", 7}, {"NL", "petfood", "2026-12-27", 21}, {"US", "food", "2026-12-27", 0},
		{"AT", "", "2026-12-27", 20}, {"AT", "food", "2026-12-27", 20}, {"AT", "petfood", "2026-12-27", 13},
		{"FR", "", "2026-12-27", 20}, {"FR", "food", "2026-12-27", 5.5}, {"FR", "petfood", "2026-12-27", 20},
		{"IE", "", "2026-12-27", 23}, {"IE", "food", "2026-12-27", 0}, {"IE", "petfood", "2026-12-27", 23}} {
		if got := vatRate(c.country, c.kind, c.date); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
	cfg := &Config{Region: Region{Countries: map[string]string{"SE": "SEK"}}, MinProducts: 1, Categories: []Category{{Name: "Coffee", VAT: "food", Weight: 1}}}
	p := &Product{Host: "a.se", Path: "/1", Category: "Coffee", Country: "SE", Currency: "SEK", Variants: []Variant{{Key: "k"}}}
	st := &Store{Products: []*Product{p}, Shops: []*Shop{{Host: "a.se"}}}
	id := p.VID(p.Variants[0])
	raw := []Obs{{Date: "2026-03-20", ID: id, Price: 112, Currency: "SEK"}, {Date: "2026-04-10", ID: id, Price: 106, Currency: "SEK"}}
	obs := st.withTax(cfg, raw, "2026-04-11")
	if len(obs) != 3 || obs[1].Date != "2026-04-01" || !obs[1].made || obs[1].Price != 112 || obs[1].Tax != 6 {
		t.Fatalf("%+v", obs)
	}
	// The shop kept the cut for nine days, then passed it on in full.
	with, _ := buildIndex(cfg, st.Products, obs, "2026-04-11")
	without, _ := buildIndex(cfg, st.Products, untaxed(obs), "2026-04-11")
	if v := with[0].Points; v[1].Value != 100 || v[2].Value != 94.64 {
		t.Errorf("with tax %v", v)
	}
	if v := without[0].Points; v[1].Value != 105.66 || v[2].Value != 100 {
		t.Errorf("without tax %v", v)
	}
	if raw[0].Net != 0 {
		t.Error("the stored prices were changed")
	}
	if o := (Obs{Price: 832.5}).tax(20, true); o.Price != 999 || o.Net != 832.5 || !o.Calc {
		t.Errorf("%+v", o)
	}
}

func TestWorld(t *testing.T) {
	mk := func(market, country, currency string, price, qty float64, net bool) *App {
		p := &Product{Host: country + ".example", Path: "/p", Name: "Bag", Category: "Food", Country: country, Currency: currency, Variants: []Variant{{Key: "k", GTIN: "00012345678905"}}}
		o := Obs{Date: "2026-12-27", ID: p.VID(p.Variants[0]), Price: price, Currency: currency, Qty: qty, Unit: "kg"}
		return &App{today: "2026-12-27", cfg: &Config{Name: "Pets", Market: market, Region: Region{Name: market, Countries: map[string]string{country: currency}}, Categories: []Category{{Name: "Food"}}},
			st: &Store{Dir: t.TempDir(), Shops: []*Shop{{Host: p.Host, Net: net}}, Products: []*Product{p}, newObs: []Obs{o}, last: map[string][2]Obs{o.ID: {{}, o}},
				FX: FX{Date: "2026-12-24", Rates: map[string]float64{currency: map[string]float64{"USD": 1, "SEK": 10}[currency]}}}}
	}
	us, se := mk("pets-na", "US", "USD", 80, 13.6078, false), mk("pets-eu", "SE", "SEK", 1000, 13.6, false)
	w, err := bridge([]*App{se, us}, t.TempDir())
	if err != nil || len(w) != 1 || w[0].cfg.Market != "pets-world" {
		t.Fatal(w, err)
	}
	dir := t.TempDir()
	if err := w[0].publishWorld(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	got, err := exec.Command("sqlite3", dir+"/search.db", "select shops, regions, gap, netgap from item; select shop, price, net, tax from offer order by shop").CombinedOutput()
	// 1000 kronor is 800 without VAT, or 80 euros: the same as in the US.
	if want := "2|2|25|0\nSE.example|1000|800|25\nUS.example|80|80|0\n"; string(got) != strings.ReplaceAll(want, "|25\n", "|25.0\n") && !strings.HasPrefix(string(got), "2|2|25.0|0.0") {
		t.Errorf("%s", got)
	}
	if one, _ := bridge([]*App{se}, t.TempDir()); len(one) != 0 {
		t.Error("one region needs no bridge")
	}
}

// In Sweden, Norway and Denmark, 20% off gives the same prices as leaving out VAT.
func TestSaleIsNotMissingVAT(t *testing.T) {
	cfg, err := loadMarket("pets-eu")
	if err != nil {
		t.Fatal(err)
	}
	st, err := openStore(t.TempDir(), cfg, "2026-12-27")
	if err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: cfg, st: st, today: "2026-12-27"}
	st.addShop(cfg, "sale.example", "SE", a.today)
	for i := range 30 {
		p := &Product{Host: "sale.example", Path: fmt.Sprint("/", i), Currency: "SEK", Variants: []Variant{{Key: "single"}}}
		st.Products = append(st.Products, p)
		st.observe(Obs{Date: a.today, ID: p.VID(p.Variants[0]), Price: math.Round(float64(99+i*10)*80) / 100, Currency: "SEK"})
	}
	a.markNetShops()
	if st.Shops[len(st.Shops)-1].Net {
		t.Error("a sale was taken for missing VAT")
	}
	if o := (Obs{Price: 247.2}).tax(25, true); o.Price != 309 || !o.Calc {
		t.Errorf("without VAT: %+v", o)
	}
	if o := (Obs{Price: 669}).tax(25, true); o.Price != 669 || o.Net != 535.2 || o.Calc {
		t.Errorf("already with VAT: %+v", o)
	}
	if o := (Obs{Price: 75}).tax(20, true); o.Price != 90 {
		t.Errorf("a British shop without VAT: %+v", o)
	}
}

// Clearing out the last few at half price is no fall in what the product
// costs, but a price that changed while it was away does count.
func TestSoldOutWaits(t *testing.T) {
	cfg, ps := indexFixture()
	o := func(d, p string, v float64, out bool) Obs {
		return Obs{Date: "2026-01-" + d, ID: "s" + p + "#", Price: v, Currency: "USD", Out: out}
	}
	start := []Obs{o("01", "/a", 100, false), o("01", "/b", 100, false)}
	s, mv := buildIndex(cfg, ps, append(start, o("02", "/a", 50, true)), "2026-01-03")
	if got := last(s[0]); got != 100 || len(mv) != 0 {
		t.Errorf("clearance moved the index to %v, movers %+v", got, mv)
	}
	s, _ = buildIndex(cfg, ps, append(start, o("02", "/a", 50, true), o("03", "/a", 121, false)), "2026-01-03")
	if got := last(s[0]); got != 110 {
		t.Errorf("back in stock: %v, want 110", got)
	}
	// Away for longer than a price keeps, it starts over.
	s, _ = buildIndex(cfg, ps, append(start, o("02", "/a", 50, true), Obs{Date: "2026-03-20", ID: "s/a#", Price: 200, Currency: "USD"}), "2026-03-20")
	if got := last(s[0]); got != 100 {
		t.Errorf("long gone: %v", got)
	}
}

func TestAmbiguousPrices(t *testing.T) {
	for _, c := range []struct {
		raw, cur, shown string
		want            float64
	}{
		{"1.290", "EUR", "1.290,00 €", 1290}, {"1.290", "SEK", "1&nbsp;290 kr", 1290}, {"1.290", "NOK", "1290,-", 1290},
		{"1.290", "EUR", "1,29 €", 1.29}, {"1.290", "EUR", "1,29 € (statt 1.290 Punkte)", 1.29}, {"1.290", "EUR", "", 1.29},
		{"149.000", "SEK", "149 kr", 149}, {"149.000", "DKK", "149,00 kr.", 149}, {"149.990", "SEK", "149,99 kr", 149.99},
		{"12.500", "NOK", "kr 12 500", 12500}, {"1.290", "EUR", "Art. 81.290,5", 1.29}, {"1.299", "EUR", "", 1299}, {"1.290", "USD", "1.290,00", 1.29},
	} {
		ld := fmt.Sprintf(`<script type="application/ld+json">{"@type":"Product","name":"Mixer","offers":{"price":"%s","priceCurrency":"%s"}}</script>`, c.raw, c.cur)
		og := fmt.Sprintf(`<meta property="og:title" content="Mixer"><meta property="product:price:amount" content="%s"><meta property="product:price:currency" content="%s">`, c.raw, c.cur)
		for _, body := range []string{ld, og} {
			p := extract(body+"<p>"+c.shown+"</p>", "/p/mixer", nil)
			if p == nil || p.Offers[0].Price != c.want {
				t.Errorf("%s %s shown as %q: %+v, want %v", c.raw, c.cur, c.shown, p, c.want)
			}
		}
	}
	p := extract(`<script type="application/ld+json">{"@type":"Product","name":"Mixer","offers":{"@type":"AggregateOffer","lowPrice":10,"highPrice":20,"priceCurrency":"EUR"}}</script>`, "/p/mixer", nil)
	if p == nil || p.Offers[0].Price != 10 || !p.Offers[0].from {
		t.Errorf("lowest of several: %+v", p)
	}
	p = extract(`<script type="application/ld+json">{"@type":"Product","name":"Mixer","offers":{"lowPrice":"999","highPrice":"1.299","priceCurrency":"EUR"}}</script>`, "/p/mixer", nil)
	if p == nil || !p.Offers[0].from {
		t.Errorf("999 to 1.299: %+v", p)
	}
	// JSON numbers with 3 fractional digits (e.g. FX-converted 237.7590 -> 237.759)
	// stay decimals unless the visible page confirms a dotted-thousands price.
	for _, c := range []struct {
		raw, cur, shown string
		want            float64
	}{
		{"237.759", "EUR", "", 237.759},
		{"10.578", "EUR", "€10.58", 10.578},
		{"1.299", "SEK", "1.299 kr", 1299},
		{"1.299", "EUR", "", 1.299},
	} {
		ld := fmt.Sprintf(`<script type="application/ld+json">{"@type":"Product","name":"Drill","offers":{"price":%s,"priceCurrency":"%s"}}</script><p>%s</p>`, c.raw, c.cur, c.shown)
		p := extract(ld, "/p/drill", nil)
		if p == nil || p.Offers[0].Price != c.want {
			t.Errorf("json number %s %s shown as %q: %+v, want %v", c.raw, c.cur, c.shown, p, c.want)
		}
	}
}

func TestThin(t *testing.T) {
	a := &App{cfg: &Config{MinProducts: 2, Categories: []Category{{Name: "Rods"}, {Name: "Reels"}, {Name: "Line"}}}, st: &Store{}}
	if got := a.thin("US"); got != "" {
		t.Errorf("all are thin: %q", got)
	}
	for _, p := range []Product{{Country: "US", Category: "Rods"}, {Country: "US", Category: "Rods"}, {Country: "US", Category: "Line"},
		{Country: "US", Category: "Line", Retired: "2026-01-01"}, {Country: "CA", Category: "Reels"}, {Country: "CA", Category: "Reels"}} {
		a.st.Products = append(a.st.Products, &p)
	}
	if got := a.thin("US"); !strings.HasSuffix(got, "first: Reels, Line.") {
		t.Errorf("US: %q", got)
	}
	a.cfg.MinShops = 2
	a.st.Products = append(a.st.Products, &Product{Host: "a", Country: "US", Category: "Reels"}, &Product{Host: "b", Country: "US", Category: "Reels"},
		&Product{Host: "c", Country: "US", Category: "Line", Variants: []Variant{{Cond: "used"}}})
	if got := a.thin("US"); !strings.HasSuffix(got, "first: Rods, Line.") {
		t.Errorf("enough rods, but from one shop (and used line ignored): %q", got)
	}
}

func TestMinShops(t *testing.T) {
	cfg, ps := indexFixture()
	cfg.MinShops = 2
	o := func(d, id string, v float64) Obs {
		return Obs{Date: "2026-01-" + d, ID: id + "#", Price: v, Currency: "USD"}
	}
	obs := []Obs{o("01", "s/a", 10), o("01", "s/b", 10), o("02", "s/a", 20)}
	if s, _ := buildIndex(cfg, ps, obs, "2026-01-02"); len(s[0].Points) != 0 {
		t.Errorf("one shop got an index: %+v", s[0].Points)
	}
	ps = append(ps, &Product{Host: "z", Path: "/c", Category: "Rods", Country: "US", Variants: []Variant{{}}})
	s, _ := buildIndex(cfg, ps, append(obs, o("03", "z/c", 10), o("04", "z/c", 20)), "2026-01-04")
	if len(s[0].Points) != 2 || s[0].Points[0].Date != "2026-01-03" || s[0].Points[0].Value != 100 {
		t.Errorf("should start when the second shop joins: %+v", s[0].Points)
	}
}

func TestCoffeeExcludes(t *testing.T) {
	cfg, err := loadMarket("coffee-eu")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		"Aleman 2 manuell espressomaskin",
		"NESPRESSO Vertuo Next kapselmaskin",
		"Wilfa WSPL-3B kaffetrakter",
		"1Zpresso K-Ultra Manuella Kaffekvarnar",
		"Fellow Aiden precisionskaffebryggare",
		"Durgol Swiss Koffiepad Ontkalker",
		"Hario V60 kaffefilter 100 stk",
		"Filterpapper för V60 Bryggare",
		"54mm Bottomless Portafilter",
		"Motta Espresso Tamper 58 mm",
		"Coffee Gift Vouchers",
	} {
		if !cfg.exclude.MatchString(fold(s)) {
			t.Errorf("expected excluded: %q", s)
		}
	}
	for _, s := range []string{
		"Brazil Bom Jardim Nº 397 (Replacement for Brazil Guima Nº 303)",
		"Filter Coffee Ethiopia 500g",
		"Lavazza Espresso Beans 1kg",
		"Nespresso Compatible Capsules 50pk",
		"Välsmakande bryggkaffe mellanrost 450g",
		"Kvarnmalet kaffe 500g",
	} {
		if cfg.exclude.MatchString(fold(s)) {
			t.Errorf("should not exclude: %q", s)
		}
	}
}

func TestObserveConfirmsJump(t *testing.T) {
	cfg := &Config{}
	newStore := func(obs ...Obs) *Store {
		t.Helper()
		dir := t.TempDir()
		st, err := openStore(dir, cfg, "2026-12-30")
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range obs {
			st.observe(o)
		}
		if err := st.save(); err != nil {
			t.Fatal(err)
		}
		st, err = openStore(dir, cfg, "2026-12-31")
		if err != nil {
			t.Fatal(err)
		}
		return st
	}

	// 1. Common Crawl price followed by >3x live jump must confirm on next crawl,
	// then deduplicate on the crawl after that.
	id := "shop.co.uk/line#single"
	st := newStore(
		Obs{Date: "2026-12-07", ID: id, Price: 2.89, Currency: "GBP", Src: "cc"},
		Obs{Date: "2026-12-28", ID: id, Price: 12.99, Currency: "GBP"},
	)
	st.observe(Obs{Date: "2026-12-31", ID: id, Price: 12.99, Currency: "GBP"})
	if len(st.newObs) != 1 {
		t.Fatalf("cc->live jump not confirmed on next crawl: newObs=%d", len(st.newObs))
	}
	st.observe(Obs{Date: "2027-01-01", ID: id, Price: 12.99, Currency: "GBP"})
	if len(st.newObs) != 1 {
		t.Fatalf("confirmed price was not deduplicated: newObs=%d", len(st.newObs))
	}

	// 2. Backfilling a CC price after the first live price (same session) still
	// arms confirmation for the next live crawl.
	st2 := newStore(Obs{Date: "2026-12-28", ID: id, Price: 12.99, Currency: "GBP"})
	st2.observe(Obs{Date: "2026-12-07", ID: id, Price: 2.89, Currency: "GBP", Src: "cc"})
	st2.newObs = nil
	st2.observe(Obs{Date: "2026-12-31", ID: id, Price: 12.99, Currency: "GBP"})
	if len(st2.newObs) != 1 {
		t.Fatalf("in-memory cc backfill did not arm confirmation: newObs=%d", len(st2.newObs))
	}

	// 3. Normal cc->live move (<3x), pack-size-only jump, and expired CC (>histCarry)
	// should all deduplicate cleanly.
	cases := []struct {
		name string
		obs  []Obs
		next Obs
	}{
		{
			name: "normal cc move",
			obs: []Obs{
				{Date: "2026-12-07", ID: id, Price: 10, Currency: "GBP", Src: "cc"},
				{Date: "2026-12-28", ID: id, Price: 12.99, Currency: "GBP"},
			},
			next: Obs{Date: "2026-12-31", ID: id, Price: 12.99, Currency: "GBP"},
		},
		{
			name: "pack jump only",
			obs: []Obs{
				{Date: "2026-12-07", ID: id, Price: 12, Currency: "GBP", Qty: 1, Unit: "ea", Src: "cc"},
				{Date: "2026-12-28", ID: id, Price: 12, Currency: "GBP", Qty: 12, Unit: "ea"},
			},
			next: Obs{Date: "2026-12-31", ID: id, Price: 12, Currency: "GBP", Qty: 12, Unit: "ea"},
		},
		{
			name: "stale cc beyond histCarry",
			obs: []Obs{
				{Date: "2025-01-01", ID: id, Price: 2.89, Currency: "GBP", Src: "cc"},
				{Date: "2026-12-28", ID: id, Price: 12.99, Currency: "GBP"},
			},
			next: Obs{Date: "2026-12-31", ID: id, Price: 12.99, Currency: "GBP"},
		},
	}
	for _, tc := range cases {
		s := newStore(tc.obs...)
		s.observe(tc.next)
		if len(s.newObs) != 0 {
			t.Errorf("%s: expected dedup, got newObs=%d", tc.name, len(s.newObs))
		}
	}

	// 4. Live >3x jump across a sold-out gap confirms on next crawl.
	stOut := newStore(
		Obs{Date: "2026-12-26", ID: id, Price: 10, Currency: "GBP"},
		Obs{Date: "2026-12-27", ID: id, Price: 10, Currency: "GBP", Out: true},
		Obs{Date: "2026-12-28", ID: id, Price: 40, Currency: "GBP"},
	)
	stOut.observe(Obs{Date: "2026-12-31", ID: id, Price: 40, Currency: "GBP"})
	if len(stOut.newObs) != 1 {
		t.Fatalf("live jump across sold-out gap not confirmed: newObs=%d", len(stOut.newObs))
	}

	// 5. Archived-only variant keeps slot 1 empty so live callers (vat/match) never read CC as live.
	stCC := newStore(Obs{Date: "2026-12-07", ID: id, Price: 2.89, Currency: "GBP", Src: "cc"})
	if stCC.last[id][1].ID != "" {
		t.Fatalf("expected empty live slot for cc-only variant, got %+v", stCC.last[id][1])
	}
}
