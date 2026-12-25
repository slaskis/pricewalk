package main

import (
	"encoding/json"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type Offer struct {
	Variant  string
	Price    float64
	Currency string
	Out      bool
}

type Page struct {
	Name, Brand, GTIN string
	Offers            []Offer
}

func (p *Page) offer(variant string) *Offer {
	for i := range p.Offers {
		if p.Offers[i].Variant == variant {
			return &p.Offers[i]
		}
	}
	return nil
}

var (
	ldRe     = regexp.MustCompile(`(?is)<script[^>]*type\s*=\s*["']?application/ld\+json[^>]*>(.*?)</script>`)
	metaRe   = regexp.MustCompile(`(?is)<meta\s[^>]*>`)
	attrRe   = regexp.MustCompile(`(?is)([a-z:_-]+)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	h1Re     = regexp.MustCompile(`(?is)<h1[^>]*>(.*?)</h1>`)
	tagRe    = regexp.MustCompile(`(?s)<[^>]*>`)
	hrefRe   = regexp.MustCompile(`(?is)<a\s[^>]*?href\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	assetRe  = regexp.MustCompile(`(?i)\.(jpe?g|png|gif|webp|svg|pdf|css|js|xml|zip|mp4)$`)
	boringRe = regexp.MustCompile(`(?i)/(cart|checkout|account|login|search|blogs?|news|pages|policies|gift-?cards?|contact|about|help|faq|reviews?|wishlist)`)
	shopify  = regexp.MustCompile(`^.*(/products/[^/]+)$`)
	qtyRe    = regexp.MustCompile(`(?i)\b(\d{1,5})\s*[- ]?\s*(packs?|pks?|pcs?|pieces?|count|ct|per pack|yards?|yds?|yd|m)\b\.?`)
	numRe    = regexp.MustCompile(`\d[\d.,\s\x{a0}]*`)
)

// cleanPath drops queries and collapses Shopify's /collections/x/products/y.
func cleanPath(u *url.URL) string {
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if m := shopify.FindStringSubmatch(p); m != nil {
		return m[1]
	}
	return p
}

func links(body, host, from string) []string {
	base, err := url.Parse("https://" + host + from)
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, m := range hrefRe.FindAllStringSubmatch(body, -1) {
		u, err := base.Parse(strings.TrimSpace(html.UnescapeString(m[1] + m[2])))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || bareHost(u.Host) != bareHost(host) {
			continue
		}
		p := cleanPath(u)
		if !seen[p] && !assetRe.MatchString(p) && !boringRe.MatchString(p) {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// extract tries structured data, then meta tags, then the learned rule.
func extract(body, path string, rule *Rule) *Page {
	if p := fromJSONLD(body, path); p != nil {
		return p
	}
	if p := fromMeta(body); p != nil {
		return p
	}
	return fromRule(body, path, rule)
}

func fromJSONLD(body, path string) *Page {
	var found []map[string]any
	for _, m := range ldRe.FindAllStringSubmatch(body, -1) {
		// Raw line breaks inside strings are a common mistake in the wild.
		s := strings.Map(func(r rune) rune {
			if r < 32 {
				return ' '
			}
			return r
		}, m[1])
		s = strings.TrimSpace(s)
		s = strings.TrimSuffix(strings.TrimPrefix(s, "<![CDATA["), "]]>")
		var v any
		if json.Unmarshal([]byte(s), &v) == nil {
			findProducts(v, &found)
		}
	}
	var pages []*Page
	var paths []string
	for _, o := range found {
		if p := toPage(o); p != nil {
			pages = append(pages, p)
			u, _ := url.Parse(text(first(o["url"], o["@id"])))
			if u == nil {
				u = &url.URL{}
			}
			paths = append(paths, cleanPath(u))
		}
	}
	if len(pages) == 1 {
		return pages[0]
	}
	for i, p := range paths { // several products: a listing, unless one is this page
		if strings.TrimSuffix(p, "/") == strings.TrimSuffix(path, "/") && p != "/" {
			return pages[i]
		}
	}
	return nil
}

func findProducts(v any, out *[]map[string]any) {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			findProducts(e, out)
		}
	case map[string]any:
		if isType(x, "Product") || isType(x, "ProductGroup") {
			*out = append(*out, x)
			return
		}
		for k, e := range x {
			if k != "itemListElement" && k != "isRelatedTo" && k != "isSimilarTo" {
				findProducts(e, out)
			}
		}
	}
}

func isType(m map[string]any, want string) bool {
	for _, t := range list(m["@type"]) {
		s := text(t)
		if s[strings.LastIndexAny(s, "/:")+1:] == want {
			return true
		}
	}
	return false
}

func list(v any) []any {
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		return x
	}
	return []any{v}
}

func text(v any) string {
	switch x := v.(type) {
	case string:
		return strings.Join(strings.Fields(html.UnescapeString(x)), " ")
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case map[string]any:
		return text(x["name"])
	case []any:
		if len(x) > 0 {
			return text(x[0])
		}
	}
	return ""
}

func first(vs ...any) any {
	for _, v := range vs {
		if text(v) != "" {
			return v
		}
	}
	return nil
}

func toPage(o map[string]any) *Page {
	p := &Page{Name: text(o["name"]), Brand: text(o["brand"]),
		GTIN: text(first(o["gtin"], o["gtin13"], o["gtin12"], o["gtin14"], o["gtin8"]))}
	addOffers(p, o["offers"], "")
	for _, v := range list(o["hasVariant"]) {
		if m, ok := v.(map[string]any); ok {
			addOffers(p, m["offers"], text(first(m["sku"], m["@id"], m["url"], m["name"])))
		}
	}
	if p.Name == "" || len(p.Offers) == 0 {
		return nil
	}
	if len(p.Offers) == 1 {
		p.Offers[0].Variant = "single"
	}
	return p
}

func addOffers(p *Page, v any, key string) {
	for _, e := range list(v) {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		if sub := list(m["offers"]); len(sub) > 0 {
			addOffers(p, sub, key)
			continue
		}
		o := Offer{Variant: key, Currency: strings.ToUpper(text(m["priceCurrency"]))}
		o.Price = parsePrice(text(first(m["price"], m["lowPrice"])))
		if o.Price == 0 {
			for _, s := range list(m["priceSpecification"]) {
				sm, _ := s.(map[string]any)
				if pt := text(sm["priceType"]); strings.Contains(pt, "ListPrice") || strings.Contains(pt, "Strikethrough") {
					continue
				}
				if o.Price = parsePrice(text(sm["price"])); o.Price > 0 {
					o.Currency = strings.ToUpper(text(first(sm["priceCurrency"], o.Currency)))
					break
				}
			}
		}
		if o.Price == 0 {
			continue
		}
		if o.Variant == "" {
			o.Variant = text(first(m["sku"], m["mpn"], m["url"], m["name"], "first"))
		}
		av := text(m["availability"])
		o.Out = strings.Contains(av, "OutOfStock") || strings.Contains(av, "SoldOut") || strings.Contains(av, "Discontinued")
		if p.offer(o.Variant) == nil {
			p.Offers = append(p.Offers, o)
		}
	}
}

func fromMeta(body string) *Page {
	m := map[string]string{}
	for _, tag := range metaRe.FindAllString(body, -1) {
		var k, v string
		for _, a := range attrRe.FindAllStringSubmatch(tag, -1) {
			switch strings.ToLower(a[1]) {
			case "property", "name", "itemprop":
				k = strings.ToLower(a[2] + a[3])
			case "content":
				v = html.UnescapeString(a[2] + a[3])
			}
		}
		if k != "" && m[k] == "" {
			m[k] = v
		}
	}
	price, cur := m["product:price:amount"], m["product:price:currency"]
	if price == "" {
		price, cur = m["og:price:amount"], m["og:price:currency"]
	}
	if price == "" && strings.HasPrefix(m["og:type"], "product") {
		price, cur = m["price"], m["pricecurrency"]
	}
	if v := parsePrice(price); v > 0 && m["og:title"] != "" {
		return &Page{Name: text(m["og:title"]), Offers: []Offer{{Variant: "meta", Price: v, Currency: strings.ToUpper(cur)}}}
	}
	return nil
}

func fromRule(body, path string, r *Rule) *Page {
	if r == nil {
		return nil
	}
	pr, err1 := regexp.Compile(r.PriceRe)
	ur, err2 := regexp.Compile(r.URLRe)
	h := h1Re.FindStringSubmatch(body)
	if err1 != nil || err2 != nil || pr.NumSubexp() < 1 || h == nil || !ur.MatchString(path) {
		return nil
	}
	m := pr.FindStringSubmatch(body)
	name := text(tagRe.ReplaceAllString(h[1], " "))
	if m == nil || name == "" {
		return nil
	}
	v := parsePrice(m[1])
	if v == 0 {
		return nil
	}
	return &Page{Name: name, Offers: []Offer{{Variant: "rule", Price: v}}}
}

// parsePrice reads 1299.00, "1,299.00", "$12" and "1 299,00".
func parsePrice(s string) float64 {
	s = numRe.FindString(s)
	s = strings.NewReplacer(" ", "", "\u00a0", "").Replace(s)
	s = strings.Trim(s, ".,")
	i := strings.LastIndexAny(s, ".,")
	if i >= 0 {
		frac := s[i+1:]
		whole := strings.NewReplacer(".", "", ",", "").Replace(s[:i])
		if len(frac) == 3 && (s[i] == ',' || strings.Count(s, ".") > 1) {
			s = whole + frac
		} else {
			s = whole + "." + frac
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 || v > 1e6 {
		return 0
	}
	return v
}

// packSize finds "10 pk" or "150 yds" in a product name.
func packSize(name string) (float64, string) {
	ms := qtyRe.FindAllStringSubmatch(name, -1)
	if len(ms) != 1 {
		return 0, "" // none, or ambiguous
	}
	n, _ := strconv.ParseFloat(ms[0][1], 64)
	switch u := strings.ToLower(ms[0][2]); {
	case n == 0:
		return 0, ""
	case strings.HasPrefix(u, "y"):
		return n, "yd"
	case u == "m":
		return n, "m"
	}
	return n, "pc"
}
