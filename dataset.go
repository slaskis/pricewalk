package main

import (
	"archive/zip"
	"bytes"
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

//go:embed data/LICENSE
var dataLicense []byte

//go:embed METHOD.md
var method []byte

type column struct{ Name, Type, Text string }

var (
	offerCols = []column{
		{"offer_id", "string", "Stable ID of one variant in one shop"},
		{"match_id", "string", "Offers with the same match_id were judged to be the identical item"},
		{"shop", "string", "The shop's host name"},
		{"country", "string", "ISO 3166-1 alpha-2"},
		{"currency", "string", "ISO 4217"},
		{"url", "string", "Product page"},
		{"name", "string", "Product name as the shop writes it"},
		{"brand", "string", ""},
		{"variant", "string", "Size, colour or model, as the shop writes it"},
		{"gtin", "string", "Barcode as 14 digits, where published"},
		{"mpn", "string", "Maker's code, where published"},
		{"category", "string", "Our own category"},
		{"coicop", "string", "COICOP 2018 sub-class"},
		{"condition", "string", "new, used, refurbished or open box. new also means not stated"},
		{"added", "date", "When we began to follow it"},
		{"active", "boolean", "false once it has disappeared from the shop"},
		{"vat_added", "boolean", "true if the shop's page data has the price without VAT, so that we added it"},
	}
	priceCols = []column{
		{"offer_id", "string", ""},
		{"date", "date", "UTC"},
		{"price", "number", "In the offer's currency, before shipping. With VAT in Europe, before sales tax in the US and Canada"},
		{"pack_size", "number", "Items, length or weight in the pack, if the name says so"},
		{"pack_unit", "string", "pc, yd, m, kg or l"},
		{"in_stock", "boolean", ""},
		{"source", "string", "live, or commoncrawl for old copies of the page"},
		{"vat_rate", "number", "VAT in percent on that date, from the country's official rates for this kind of goods. Our calculation, not the shop's statement"},
		{"price_without_tax", "number", "price without that VAT"},
	}
	indexCols = []column{
		{"date", "date", "UTC"},
		{"country", "string", "ISO 3166-1 alpha-2, or ALL"},
		{"category", "string", "Our own category, or ALL"},
		{"coicop", "string", "COICOP 2018 sub-class"},
		{"index", "number", "100 on the first date of the series"},
		{"products", "integer", "Products behind the value"},
		{"index_without_tax", "number", "The same index from prices without tax. It only differs once a rate has changed"},
		{"low", "number", "Lower end of the 90% band"},
		{"high", "number", "Upper end of the 90% band"},
	}
)

func header(cols []column) []string {
	var h []string
	for _, c := range cols {
		h = append(h, c.Name)
	}
	return h
}

func toCSV(rows [][]string) []byte {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	w.WriteAll(rows) // writing to memory cannot fail
	return b.Bytes()
}

func offerID(vid string) string {
	h := sha256.Sum256([]byte(vid))
	return hex.EncodeToString(h[:8])
}

// coicop is the category's own code, or else the market's.
func (c *Config) coicop(category string) string {
	for _, k := range c.Categories {
		if k.Name == category && k.Coicop != "" {
			return k.Coicop
		}
	}
	return c.Coicop
}

// writeDataset publishes everything a market knows as plain CSV, zipped with its
// method, licence and column descriptions.
func writeDataset(dir, market, today string, cfg *Config, st *Store, obs []Obs, series, net []Series) error {
	added := map[string]bool{} // by the newest price
	for _, o := range obs {
		added[o.ID] = o.Calc
	}
	match := map[string]string{}
	for _, g := range groups(cfg, st) {
		id := ""
		for _, r := range g {
			if x := offerID(r.p.VID(r.v)); id == "" || x < id {
				id = x
			}
		}
		for _, r := range g {
			match[r.p.VID(r.v)] = id
		}
	}
	offers, known := [][]string{header(offerCols)}, map[string]bool{}
	for _, p := range st.Products {
		if p.Category == excluded {
			continue
		}
		for _, v := range p.Variants {
			vid := p.VID(v)
			known[vid] = true
			offers = append(offers, []string{offerID(vid), cmp.Or(match[vid], offerID(vid)), p.Host, p.Country, p.Currency,
				"https://" + p.Host + p.Path, p.Name, p.Brand, v.Label, v.GTIN, v.MPN, p.Category, cfg.coicop(p.Category),
				cmp.Or(v.Cond, "new"), p.Added, strconv.FormatBool(p.Retired == "" && !v.Gone), strconv.FormatBool(added[vid])})
		}
	}
	slices.SortFunc(offers[1:], func(a, b []string) int { return cmp.Or(cmp.Compare(a[5], b[5]), cmp.Compare(a[0], b[0])) })

	prices := [][]string{header(priceCols)}
	for _, o := range obs {
		if !known[o.ID] || o.made {
			continue
		}
		size, src := "", "live"
		if o.Qty > 0 {
			size = num(o.Qty)
		}
		if o.Src == "cc" {
			src = "commoncrawl"
		}
		prices = append(prices, []string{offerID(o.ID), o.Date, num(o.Price), size, o.Unit, strconv.FormatBool(!o.Out), src, num(o.Tax), num(round(o.Net))})
	}

	index := [][]string{header(indexCols)}
	for i, s := range series {
		for j, p := range s.Points {
			index = append(index, []string{p.Date, s.Region, cmp.Or(s.Category, "ALL"), cfg.coicop(s.Category), num(p.Value), strconv.Itoa(p.N), num(net[i].Points[j].Value), num(cmp.Or(p.Low, p.Value)), num(cmp.Or(p.High, p.Value))})
		}
	}

	type field struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Text string `json:"description,omitempty"`
	}
	resource := func(name string, cols []column) map[string]any {
		var fs []field
		for _, c := range cols {
			fs = append(fs, field(c))
		}
		return map[string]any{"name": name, "path": name + ".csv", "profile": "tabular-data-resource", "schema": map[string]any{"fields": fs}}
	}
	pkg, err := json.MarshalIndent(map[string]any{
		"name": slug + "-" + market, "title": title + ": " + cfg.title(), "description": "Prices of " + cfg.Topic + ". Shops there show prices " + cfg.Tax + ".", "version": today, "created": today + "T00:00:00Z",
		"homepage":  "https://slaskis.github.io/pricewalk/",
		"licenses":  []any{map[string]string{"name": "CC0-1.0", "path": "https://creativecommons.org/publicdomain/zero/1.0/"}},
		"resources": []any{resource("offers", offerCols), resource("prices", priceCols), resource("index", indexCols)},
	}, "", "  ")
	if err != nil {
		return err
	}
	day, err := time.Parse(time.DateOnly, today)
	if err != nil {
		return err
	}
	var z bytes.Buffer
	zw := zip.NewWriter(&z)
	for _, f := range []struct {
		name string
		body []byte
	}{{"offers.csv", toCSV(offers)}, {"prices.csv", toCSV(prices)}, {"index.csv", toCSV(index)},
		{"datapackage.json", pkg}, {"METHOD.md", method}, {"LICENSE", dataLicense}} {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: f.name, Method: zip.Deflate, Modified: day})
		if err != nil {
			return err
		}
		if _, err := w.Write(f.body); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("dataset: %w", err)
	}
	if err := writeFile(filepath.Join(dir, "index.csv"), toCSV(index)); err != nil {
		return err
	}
	return writeFile(filepath.Join(dir, slug+"-"+market+".zip"), z.Bytes())
}
