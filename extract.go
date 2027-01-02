package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type Offer struct {
	Variant
	Price    float64
	Currency string
	Out      bool
	alt      float64 // the other way to read the price, where the page has to tell
	from     bool    // the lowest of several prices
}

type Page struct {
	Name, Brand string
	Offers      []Offer
}

var (
	ldRe     = regexp.MustCompile(`(?is)<script[^>]*type\s*=\s*["']?application/ld\+json[^>]*>(.*?)</script>`)
	metaRe   = regexp.MustCompile(`(?is)<meta\s[^>]*>`)
	attrRe   = regexp.MustCompile(`(?is)([a-z:_-]+)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	h1Re     = regexp.MustCompile(`(?is)<h1[^>]*>(.*?)</h1>`)
	tagRe    = regexp.MustCompile(`(?s)<[^>]*>`)
	hrefRe   = regexp.MustCompile(`(?is)<a\s[^>]*?href\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	assetRe  = regexp.MustCompile(`(?i)\.(jpe?g|png|gif|webp|svg|pdf|css|js|xml|zip|mp4)$`)
	boringRe = regexp.MustCompile(`(?i)/(cart|checkout|account|login|search|blogs?|news|pages|policies|contact|about|help|faq|reviews?|wishlist)|gift-?card|presentkort|gutschein|gavekort|cadeau(bon|kaart)|carte-?cadeau|cheque-?cadeau` +
		`|/(basket|bag|stores?|store-?finder|careers|delivery|returns|kundvagn|varukorg|kassa|logga-in|mitt-konto|mina-sidor|kundtjanst|kundservice|om-oss|kontakta?(-oss)?|(kop)?villkor|integritetspolicy|artiklar` +
		`|warenkorb|kasse|anmelden|mein-konto|kundenkonto|konto|kundenservice|impressum|datenschutz|agb|versand|widerruf|magazin|ratgeber|merkzettel|wunschliste|ueber-uns` +
		`|handlekurv|logg-inn|min-side|kundeservice|kontakt-oss|(salgs|handels)?betingelser|personvern|kurv|indkobskurv|log-ind|om-os|privatlivspolitik` +
		`|winkelwagen|winkelmand(je)?|inloggen|klantenservice|over-ons|algemene-voorwaarden|verzending|retourneren|vacatures|winkels` +
		`|panier|commande|connexion|mon-compte|compte|service-client|a-propos|mentions-legales|cgv|livraison|retours|favoris|magasins|actualites)(/|\.|$)`)
	shopify = regexp.MustCompile(`^.*(/products/[^/]+)$`)
	qtyRe   = regexp.MustCompile(`(?i)\b(\d{1,5})(?:\s*[- ]?\s*(packs?|pks?|pcs?|pieces?|count|ct|per pack|er[- ]?(?:pack|set)|yards?|yds?|yd|met(?:er|re)s?)|\s*[- ]?\s*(capsules?|dosettes?|kapseln|kapslar|kapsler|pods|stuks|stykker?)|\s+(st|stk|stuck|styck|stycken)|\s*-?(pack|p))\b\.?`)
	longRe  = regexp.MustCompile(`\b(\d{3,4}) ?(m)\b`) // "28M" is a rod's power, "300m" is line
	massRe  = regexp.MustCompile(`(?i)(?:\b(\d{1,3})\s*(?:x|×|\*)\s*|\b)(\d+(?:[.,]\d+)?)\s*-?(kg|g|gr|gram|lbs?|pounds?|oz|ml|cl|l|litres?|liters?|liter)\b\.?(?:\s*(?:x|×|\*)\s*(\d{1,3})\b)?`)
	packRe  = regexp.MustCompile(`(?i)\b\d+\s*-?(er)?[- ]?(pack|pk)s?\b`)
	// A sign that a page shows prices, in any of the currencies we know.
	moneyRe  = regexp.MustCompile(`[$€£]|&(euro|pound);|(?i:\d\s*(&nbsp;|\x{a0})?(kr\b|sek\b|nok\b|dkk\b|eur\b|:-|,-))`)
	badGTIN  = regexp.MustCompile(`("(?:gtin\d*|barcode|sku|mpn)"\s*:\s*)(0\d+)`)
	badComma = regexp.MustCompile(`,\s*([}\]])`)
	itemRe   = regexp.MustCompile(`(?is)<[^>]*itemprop\s*=\s*["']?offers\b[^>]*>`)
	shopMeta = regexp.MustCompile(`(?m)var meta = (\{.*\});\s*$`)
	shopCur  = regexp.MustCompile(`Shopify\.currency\s*=\s*\{"active":"([A-Z]{3})"`)
	shopCtry = regexp.MustCompile(`Shopify\.country\s*=\s*"([A-Z]{2})"`)
	variant  = regexp.MustCompile(`[?&](?:variant|sku)=([^&#]+)`)
	numRe    = regexp.MustCompile(`\d[\d.,\s\x{a0}\x{202f}\x{2009}]*`)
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

// storefronts counts links to sibling hosts, such as shop.example.com from
// www.example.com, that look like a store.
func storefronts(body, host string, into map[string]int) {
	for _, m := range hrefRe.FindAllStringSubmatch(body, -1) {
		u, err := url.Parse(strings.TrimSpace(html.UnescapeString(m[1] + m[2])))
		if err == nil && u.Host != "" && bareHost(u.Host) != bareHost(host) && strings.HasSuffix(u.Host, "."+bareHost(host)) &&
			(strings.Contains(u.Path, "/collections/") || strings.Contains(u.Path, "/products/") || regexp.MustCompile(`^(shop|store|catalog)\.`).MatchString(u.Host)) {
			into[u.Host]++
		}
	}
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
// Shopify pages also carry a tidy variant list, which fills in what is missing.
func extract(body, path string, rule *Rule) (pg *Page) {
	defer func() { // one odd page must not end the run for every market
		if e := recover(); e != nil {
			log.Printf("reading %s: %v", path, e)
			pg = nil
		}
	}()
	p := fromJSONLD(body, path)
	if p == nil {
		p = fromMicrodata(body)
	}
	p = withShopify(p, body)
	if p == nil {
		p = fromMeta(body)
	}
	if p == nil {
		p = fromRule(body, path, rule)
	}
	if p == nil {
		return nil
	}
	// The currency a Shopify page is really priced in. Themes get this wrong in
	// their tags: a Canadian shop may show US visitors dollars marked CAD.
	cur := ""
	if m := shopCur.FindStringSubmatch(body); m != nil {
		cur = m[1]
	}
	seen := map[string]bool{}
	codes := shopifyCodes(body)
	var keep []Offer
	shown := ""
	for _, o := range p.Offers {
		if o.alt > 0 {
			if shown == "" {
				shown = tagRe.ReplaceAllString(hiddenRe.ReplaceAllString(body, " "), " ")
				shown = html.UnescapeString(shown)
			}
			if shows(shown, o.alt) && !shows(shown, o.Price) {
				o.Price = o.alt
			}
		}
		o.GTIN = cmp.Or(o.GTIN, codes[o.Key])
		if cur != "" {
			o.Currency = cur
		}
		o.GTIN = cleanGTIN(o.GTIN)
		o.Cond = condition(o.Label, p.Name, path, o.Cond)
		if len(p.Offers) == 1 && o.Key == "" {
			o.Key = "single"
		}
		if o.Key == "" {
			o.Key = strings.Join(strings.Fields(o.SKU+o.GTIN+o.Label), "-")
		}
		if o.Key != "" && !seen[o.Key] && len(keep) < 80 {
			seen[o.Key] = true
			keep = append(keep, o)
		}
	}
	if p.Offers = keep; len(keep) == 0 {
		return nil
	}
	return p
}

var (
	newRe  = regexp.MustCompile(`(?i)\b(brand new|new|sealed|neu|neuware|ny|nytt|nya|nieuw|nieuwe|neuf|neuve)\b`)
	condRe = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"refurbished", regexp.MustCompile(`(?i)\b(refurb\w*|generaluberholt\w*|wiederaufbereitet\w*|rekonditionera[dt]\w*|renoverad\w*|reconditionne\w*|renewed|recertified|reconditioned|RefurbishedCondition)\b`)},
		{"open box", regexp.MustCompile(`(?i)\b(open[- ]box|ex[- ]display|b-ware|fyndvara|demoex(emplar)?|vorfuhr\w*|deballe\w*)\b`)},
		{"used", regexp.MustCompile(`(?i)\b(used|begagna[dt]\w*|gebraucht\w*|brukt|brugt|gebruikt|tweedehands|d.occasion|seconde[- ]main|pre[- ]?(owned|played|loved)|second[- ]?hand|loose (cart\w*|disc|disk)|complete in box|cib|(cart|cartridge|disc|disk|game) only|no (box|manual|case)|UsedCondition|DamagedCondition)\b`)},
	}
)

// condition reads what is said closest to the variant first. Shops often tag a
// whole page as new while offering a "Pre-Owned" option on it.
func condition(label, name, path, schema string) string {
	for i, s := range []string{label, name, strings.ReplaceAll(path, "/", " "), schema} {
		s = fold(s)
		for _, c := range condRe {
			if c.re.MatchString(s) {
				return c.name
			}
		}
		if i == 0 && newRe.MatchString(s) {
			return ""
		}
	}
	return ""
}

// cleanGTIN pads a barcode to 14 digits and drops it if the check digit is wrong.
func cleanGTIN(s string) string {
	s = strings.TrimSpace(s)
	if n := len(s); n != 8 && (n < 11 || n > 14) {
		return ""
	}
	s = strings.Repeat("0", 14-len(s)) + s
	sum := 0
	for i, r := range s {
		if r < '0' || r > '9' {
			return ""
		}
		if d := int(r - '0'); i%2 == 0 {
			sum += 3 * d
		} else {
			sum += d
		}
	}
	if sum%10 != 0 || strings.Trim(s, "0") == "" {
		return ""
	}
	return s
}

// shopifyCodes finds barcodes by variant ID. They sit in the theme's own variant
// list, which is separate from the analytics list that withShopify reads.
func shopifyCodes(body string) map[string]string {
	out := map[string]string{}
	const list = `"variants":[`
	for {
		i := strings.Index(body, list)
		if i < 0 {
			return out
		}
		body = body[i+len(list)-1:]
		var vs []struct {
			ID      json.RawMessage `json:"id"` // a number or a string
			Barcode string          `json:"barcode"`
		}
		if json.NewDecoder(strings.NewReader(body)).Decode(&vs) != nil {
			continue
		}
		for _, v := range vs {
			if v.Barcode != "" {
				out[strings.Trim(string(v.ID), `"`)] = v.Barcode
			}
		}
	}
}

// withShopify adds variant names to p, or builds a page if p is nil.
func withShopify(p *Page, body string) *Page {
	m := shopMeta.FindStringSubmatch(body)
	if m == nil {
		return p
	}
	var meta struct {
		Product struct {
			Vendor   string
			Variants []struct {
				ID    int64
				Price float64
				Name  string
				Title string `json:"public_title"`
				SKU   string
			}
		}
	}
	// The object may be followed by more statements on the same line.
	if json.NewDecoder(strings.NewReader(m[1])).Decode(&meta) != nil || len(meta.Product.Variants) == 0 {
		return p
	}
	vs := meta.Product.Variants
	if p == nil || len(vs) > len(p.Offers) {
		old := p
		name := strings.TrimSuffix(vs[0].Name, " - "+vs[0].Title)
		p = &Page{Name: text(name), Brand: text(meta.Product.Vendor)}
		for _, v := range vs {
			if v.Price > 0 {
				p.Offers = append(p.Offers, Offer{Price: v.Price / 100,
					Variant: Variant{Key: strconv.FormatInt(v.ID, 10), Label: text(v.Title), SKU: text(v.SKU)}})
			}
		}
		if old == nil {
			return p
		}
		for i := range p.Offers { // keep codes and stock from the structured data
			for _, o := range old.Offers {
				if o.Key == p.Offers[i].Key || o.SKU != "" && o.SKU == p.Offers[i].SKU {
					p.Offers[i].GTIN, p.Offers[i].MPN, p.Offers[i].Out, p.Offers[i].Cond = o.GTIN, o.MPN, o.Out, o.Cond
				}
			}
		}
		if len(p.Offers) == 0 {
			return old
		}
		return p
	}
	if p.Brand == "" {
		p.Brand = text(meta.Product.Vendor)
	}
	for i := range p.Offers {
		o := &p.Offers[i]
		for _, v := range vs {
			id := strconv.FormatInt(v.ID, 10)
			if o.Key == id || o.SKU != "" && o.SKU == v.SKU || len(vs) == 1 && len(p.Offers) == 1 {
				o.Key = id
				if v.Title != "" {
					o.Label = text(v.Title)
				}
				break
			}
		}
	}
	return p
}

// fromMicrodata reads schema.org offers written as itemprop attributes.
func fromMicrodata(body string) *Page {
	at := itemRe.FindAllStringIndex(body, -1)
	h := h1Re.FindStringSubmatch(body)
	if len(at) == 0 || h == nil {
		return nil
	}
	p := &Page{Name: text(tagRe.ReplaceAllString(h[1], " "))}
	if i := strings.Index(body, `itemprop="brand"`); i >= 0 {
		p.Brand = props(body[i:min(len(body), i+600)])["name"]
	}
	for i, x := range at {
		end := min(len(body), x[1]+8000)
		if i+1 < len(at) {
			end = min(end, at[i+1][0])
		}
		m := props(body[x[0]:end])
		o := Offer{Currency: strings.ToUpper(m["pricecurrency"]), Price: parsePrice(m["price"]),
			Out: isOut(m["availability"]), Variant: Variant{SKU: m["sku"], MPN: m["mpn"], Label: m["name"], Cond: m["itemcondition"]}}
		for _, k := range []string{"gtin14", "gtin13", "gtin12", "gtin8", "gtin"} {
			if o.GTIN == "" {
				o.GTIN = m[k]
			}
		}
		if o.Price > 0 {
			p.Offers = append(p.Offers, o)
		}
	}
	if p.Name == "" || len(p.Offers) == 0 || isListing(p, body) {
		return nil
	}
	return p
}

var productRe = regexp.MustCompile(`(?i)itemtype\s*=\s*["']https?://schema\.org/Product["']`)

// shelfRe matches addresses that are shelves, not products, in most shop systems.
var shelfRe = regexp.MustCompile(`(?i)/((product-)?categor(y|ie|ies)|(produkt-?)?kategori(e|en|er)?|collections?|marken|marques?|varumarken|varumarke|merken|merker|maerker|brands?)/`)

// isListing spots category pages: several products, whose names have little to
// do with the heading.
func isListing(p *Page, body string) bool {
	coded := false
	for _, o := range p.Offers {
		coded = coded || o.SKU != "" || o.MPN != "" || o.GTIN != ""
	}
	if len(p.Offers) < 2 || coded && len(productRe.FindAllStringIndex(body, 3)) < 2 {
		return false
	}
	title := map[string]bool{}
	for _, w := range words(p.Name) {
		title[w] = true
	}
	odd := 0
	for _, o := range p.Offers {
		ws, hit := words(o.Label), 0
		for _, w := range ws {
			if title[w] {
				hit++
			}
		}
		if len(ws) >= 2 && hit*2 < len(title) {
			odd++
		}
	}
	return odd*2 > len(p.Offers)
}

// props collects the first value of each itemprop in a piece of HTML.
func props(s string) map[string]string {
	out := map[string]string{}
	for _, at := range tagRe.FindAllStringIndex(s, -1) {
		var k, v string
		for _, a := range attrRe.FindAllStringSubmatch(s[at[0]:at[1]], -1) {
			switch strings.ToLower(a[1]) {
			case "itemprop":
				k = strings.ToLower(a[2] + a[3])
			case "content", "href":
				v = a[2] + a[3]
			}
		}
		if k == "" {
			continue
		}
		if v == "" {
			v, _, _ = strings.Cut(s[at[1]:], "<")
		}
		if v = text(v); out[k] == "" {
			out[k] = v
		}
	}
	return out
}

func isOut(s string) bool {
	return strings.Contains(s, "OutOfStock") || strings.Contains(s, "SoldOut") || strings.Contains(s, "Discontinued")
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
		if json.Unmarshal([]byte(s), &v) != nil {
			s = badComma.ReplaceAllString(badGTIN.ReplaceAllString(s, `$1"$2"`), "$1")
			if json.Unmarshal([]byte(s), &v) != nil {
				continue
			}
		}
		findProducts(v, &found)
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

func gtin(m map[string]any) string {
	return text(first(m["gtin"], m["gtin13"], m["gtin12"], m["gtin14"], m["gtin8"], m["barcode"]))
}

func toPage(o map[string]any) *Page {
	p := &Page{Name: text(o["name"]), Brand: text(o["brand"])}
	subs := list(o["hasVariant"])
	if len(subs) == 0 {
		addOffers(p, o["offers"], Variant{SKU: text(o["sku"]), MPN: text(o["mpn"]), GTIN: gtin(o)})
	}
	for _, v := range subs {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		// "Reel - 3000" under the group "Reel" is the variant "3000".
		label := strings.Trim(strings.TrimPrefix(text(m["name"]), p.Name), " -–|,/")
		for _, x := range append([]any{m["color"], m["size"]}, list(m["additionalProperty"])...) {
			t := text(x)
			if pv, ok := x.(map[string]any); ok {
				t = text(pv["value"])
			}
			if t != "" && !strings.Contains(strings.ToLower(label), strings.ToLower(t)) {
				label = strings.Trim(label+", "+t, ", ")
			}
		}
		addOffers(p, m["offers"], Variant{Label: label, SKU: text(m["sku"]), MPN: text(m["mpn"]), GTIN: gtin(m)})
	}
	if p.Name == "" || len(p.Offers) == 0 {
		return nil
	}
	return p
}

func addOffers(p *Page, v any, base Variant) {
	offers := list(v)
	for _, e := range offers {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		if sub := list(m["offers"]); len(sub) > 0 {
			addOffers(p, sub, base)
			continue
		}
		o := Offer{Variant: base, Currency: strings.ToUpper(text(m["priceCurrency"]))}
		if len(offers) > 1 { // identifiers on the product can't belong to all of them
			o.Variant = Variant{}
		}
		if t := text(m["sku"]); t != "" {
			o.SKU = t
		}
		if t := text(m["mpn"]); t != "" {
			o.MPN = t
		}
		if t := gtin(m); t != "" {
			o.GTIN = t
		}
		if t := text(m["name"]); t != "" && o.Label == "" && t != p.Name {
			o.Label = strings.Trim(strings.TrimPrefix(t, p.Name), " -–|,/")
		}
		if u := variant.FindStringSubmatch(text(m["url"])); u != nil {
			o.Key = u[1]
		}
		o.Price, o.alt = jsonPrice(first(m["price"], m["lowPrice"]), o.Currency)
		hi, _ := jsonPrice(m["highPrice"], o.Currency)
		o.from = text(m["price"]) == "" && hi > o.Price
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
		if o.Price > 0 {
			o.Out = isOut(text(m["availability"]))
			o.Cond = text(m["itemCondition"])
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
	if v := priceIn(price, cur); v > 0 && m["og:title"] != "" {
		return &Page{Name: text(m["og:title"]), Offers: []Offer{{Variant: Variant{Key: "single"}, Price: v, alt: otherwise(price, cur), Currency: strings.ToUpper(cur)}}}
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
	if m != nil {
		m[1] = html.UnescapeString(m[1]) // 1&#160;299
	}
	name := text(tagRe.ReplaceAllString(h[1], " "))
	if m == nil || name == "" {
		return nil
	}
	v := parsePrice(m[1])
	if dotted.MatchString(strings.TrimSpace(m[1])) { // for people, 1.290 is a thousand and more
		v = parsePrice(strings.ReplaceAll(m[1], ".", ""))
	}
	if v == 0 {
		return nil
	}
	return &Page{Name: name, Offers: []Offer{{Variant: Variant{Key: "single"}, Price: v}}}
}

// jsonPrice reads a JSON-LD price field. JSON numbers are already floats (such
// as 237.759 from an FX conversion), so keep them as decimals unless the visible
// page shows a dotted-thousands price (e.g. unquoted 1.299 shown as 1.299 kr).
func jsonPrice(v any, currency string) (float64, float64) {
	if n, ok := v.(float64); ok {
		if n <= 0 || n > 1e6 {
			return 0, 0
		}
		var alt float64
		if s := strconv.FormatFloat(n, 'f', -1, 64); dottedCurrency(currency) && dotted.MatchString(s) && strings.Count(s, ".") == 1 {
			alt = parsePrice(strings.ReplaceAll(s, ".", ""))
		}
		return n, alt
	}
	s := text(v)
	return priceIn(s, currency), otherwise(s, currency)
}

// priceIn reads a price meant for machines, where a dot should be the decimal
// sign. Some shops on the continent still write 1.299 for 1299. A last zero may
// be padding, as in 149.000, so those stay as they are unless the page says
// otherwise.
func priceIn(s, currency string) float64 {
	if dottedCurrency(currency) {
		if t := strings.TrimSpace(s); dotted.MatchString(t) && !strings.HasSuffix(t, "0") {
			s = strings.ReplaceAll(t, ".", "")
		}
	}
	return parsePrice(s)
}

// otherwise is the thousands in a price such as 1.290, which priceIn takes for 1.29.
func otherwise(s, currency string) float64 {
	s = strings.TrimSpace(s)
	if v := priceIn(s, currency); v == 0 || !strings.HasSuffix(s, "0") || !dotted.MatchString(s) || strings.Count(s, ".") > 1 {
		return 0
	}
	if !dottedCurrency(currency) {
		return 0
	}
	return parsePrice(strings.ReplaceAll(s, ".", ""))
}

// shows tells if a text for people has this price: 1.290, 1 290,00 or 1290 kr
// for 1290, and 1,29 for 1.29.
func shows(text string, price float64) bool {
	whole, frac := math.Modf(math.Round(price*100) / 100)
	w := strconv.FormatFloat(whole, 'f', 0, 64)
	for i := len(w) - 3; i > 0; i -= 3 {
		w = w[:i] + `[.\s\x{a0}\x{202f}\x{2009}']?` + w[i:]
	}
	end := `(?:[.,](?:00|-|–)|[^\d.,]|[.,]\D|$)`
	if c := int(math.Round(frac * 100)); c > 0 {
		end = fmt.Sprintf(`[.,]%02d(?:\D|$)`, c)
	}
	return regexp.MustCompile(`(?:^|[^\d.,])` + w + end).MatchString(text)
}

var hiddenRe = regexp.MustCompile(`(?is)<(?:script|style|template)\b.*?</(?:script|style|template)>`)

// parsePrice reads 1299.00, "1,299.00", "$12" and "1 299,00".
func parsePrice(s string) float64 {
	s = numRe.FindString(s)
	s = strings.Join(strings.Fields(s), "") // also drops the no-break kinds of space
	s = strings.Trim(s, ".,")
	i := strings.LastIndexAny(s, ".,")
	if i >= 0 {
		frac := s[i+1:]
		whole := strings.NewReplacer(".", "", ",", "").Replace(s[:i])
		if len(frac) == 3 && whole != "0" && len(whole) <= 6 && (s[i] == ',' || strings.Count(s, ".") > 1) {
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

var dotted = regexp.MustCompile(`^\D*[1-9]\d{0,2}(\.\d{3})+\D*$`)

// packSize finds "10 pk", "150 yds" or, for goods sold by content, "12 kg" in a
// variant label or else the product name.
func packSize(name, label string, contents bool) (float64, string) {
	for _, s := range []string{fold(label), fold(name)} {
		if contents {
			if q, u, any := massOf(s); any {
				return q, u
			}
		}
		ms := qtyRe.FindAllStringSubmatch(s, -1)
		if len(ms) == 0 {
			ms = longRe.FindAllStringSubmatch(s, -1)
		}
		if len(ms) > 1 {
			return 0, "" // ambiguous
		}
		if len(ms) == 0 {
			continue
		}
		n, _ := strconv.ParseFloat(ms[0][1], 64)
		u := strings.ToLower(strings.Join(ms[0][2:], ""))
		switch {
		case n == 0, n <= 4 && (u == "pc" || u == "piece"): // a rod that comes apart, not a pack
			return 0, ""
		case strings.HasPrefix(u, "y"):
			return n, "yd"
		case strings.HasPrefix(u, "met"), u == "m":
			return n, "m"
		}
		return n, "pc"
	}
	return 0, ""
}

// massOf reads weights and volumes as kg and l. Metric wins, as in "13.6 kg (30
// lb)". Two different ones, or a range, say nothing sure: "for dogs 10-20 kg".
var rangeRe = regexp.MustCompile(`(?i)(\d\s*(kg|g|lbs?|oz|ml|l)?\s*[-–]|[<>])$`) // "10-" or "10 kg -", but not "Danche -"

// Americans often write .85 oz.
var bareRe = regexp.MustCompile(`(^|[^\w.,])\.(\d)`)

func massOf(s string) (float64, string, bool) {
	s = bareRe.ReplaceAllString(s, "${1}0.$2")
	unit := map[string]struct {
		f    float64
		u    string
		rank int
	}{"kg": {1, "kg", 0}, "g": {.001, "kg", 0}, "gr": {.001, "kg", 0}, "gram": {.001, "kg", 0}, "ml": {.001, "l", 0}, "cl": {.01, "l", 0}, "l": {1, "l", 0},
		"lb": {.45359237, "kg", 1}, "pound": {.45359237, "kg", 1}, "oz": {.028349523, "kg", 1}}
	best, bestU, rank, clash := 0.0, "", 2, false
	for _, m := range massRe.FindAllStringSubmatchIndex(s, -1) {
		at := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return s[m[2*i]:m[2*i+1]]
		}
		before := strings.TrimRight(s[:m[0]], " ")
		if rangeRe.MatchString(before) {
			return 0, "", true
		}
		u := strings.ToLower(at(3))
		if strings.HasPrefix(u, "lit") {
			u = "l"
		}
		x := unit[cmp.Or(map[string]string{"lbs": "lb", "pounds": "pound"}[u], u)]
		num := strings.ReplaceAll(at(2), ",", ".")
		if x.f < .01 && dotted.MatchString(num) { // "1.000 g" is a kilo
			num = strings.ReplaceAll(num, ".", "")
		}
		n, _ := strconv.ParseFloat(num, 64)
		for _, i := range []int{1, 4} { // "12 x 85 g" or "85 g x 12"
			if k, _ := strconv.ParseFloat(at(i), 64); k > 0 {
				n *= k
			}
		}
		n = math.Round(n*x.f*1e4) / 1e4
		switch {
		case n == 0 || x.rank > rank:
		case x.rank < rank:
			best, bestU, rank, clash = n, x.u, x.rank, false
		case n != best || x.u != bestU:
			clash = true
		}
	}
	if clash || best > 0 && packRe.MatchString(s) { // is "500 ml (6 pack)" half a litre or three?
		return 0, "", true
	}
	return best, bestU, best > 0
}
