package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Eurostat publishes a consumer price index per country and month for the same
// COICOP 2018 classes that we use. It rests on far better samples than ours, so
// it is the yardstick. It is shown beside our index and never mixed into it.
const eurostat = "https://ec.europa.eu/eurostat/api/dissemination/statistics/1.0/data/prc_hicp_minr"

// Official is what we keep of it, in data/official.json. Unlike the rest of the
// data it isn't ours to give away: it is Eurostat's, under CC BY 4.0.
type Official struct {
	Date    string                                `json:"date"` // when we asked
	Source  string                                `json:"source"`
	Licence string                                `json:"licence"`
	Labels  map[string]string                     `json:"labels"`
	Values  map[string]map[string]map[string]f64s `json:"values"` // country, code, year; 2025 = 100
}

// f64s holds the twelve months of a year, zero where there is no value.
type f64s [12]float64

// OfficialSeries is one of its indexes as published next to ours.
type OfficialSeries struct {
	Country  string          `json:"country"`
	Category string          `json:"category"` // of ours; empty for the headline
	Coicop   string          `json:"coicop"`
	Label    string          `json:"label"`
	Points   []OfficialPoint `json:"points"`
}

type OfficialPoint struct {
	Month string  `json:"m"`
	Value float64 `json:"v"`
}

func hicpCode(coicop string) string { return "CP" + strings.ReplaceAll(coicop, ".", "") }

var durability = regexp.MustCompile(`\s*\((ND|SD|D|S)\)$`)

// readOfficial takes the classes we follow out of an answer in JSON-stat, where
// all values sit in one row and the dimensions tell what each stands for.
func (o *Official) readOfficial(country string, b []byte, want map[string]bool) error {
	var x struct {
		ID        []string
		Size      []int
		Value     map[string]float64
		Dimension map[string]struct {
			Category struct {
				Index map[string]int
				Label map[string]string
			}
		}
	}
	if err := json.Unmarshal(b, &x); err != nil {
		return err
	}
	step, stride := map[string]int{}, 1
	if len(x.ID) != len(x.Size) {
		return fmt.Errorf("unexpected answer")
	}
	for i := len(x.ID) - 1; i >= 0; i-- {
		step[x.ID[i]] = stride
		stride *= x.Size[i]
		if d := x.ID[i]; d != "coicop18" && d != "time" && x.Size[i] != 1 {
			return fmt.Errorf("%d values of %s, expected one", x.Size[i], d)
		}
	}
	codes, months := x.Dimension["coicop18"].Category, x.Dimension["time"].Category
	n := 0
	for code, i := range codes.Index {
		if !want[code] {
			continue
		}
		years := map[string]f64s{}
		for month, j := range months.Index {
			t, err := time.Parse("2006-01", month)
			if v, ok := x.Value[fmt.Sprint(i*step["coicop18"]+j*step["time"])]; ok && err == nil {
				y := years[month[:4]]
				y[t.Month()-1] = v
				years[month[:4]] = y
				n++
			}
		}
		if len(years) > 0 {
			o.Labels[code] = durability.ReplaceAllString(codes.Label[code], "")
			if o.Values[country] == nil {
				o.Values[country] = map[string]map[string]f64s{}
			}
			o.Values[country][code] = years
		}
	}
	if n == 0 {
		return fmt.Errorf("none of our classes in the answer")
	}
	return nil
}

// updateOfficial asks once a week, since new months come once a month. A country
// that fails keeps its older values.
func updateOfficial(ctx context.Context, f *Fetcher, data, today string, cfgs []*Config) error {
	path := filepath.Join(data, "official.json")
	var o Official
	if err := readJSON(path, &o); err != nil {
		return err
	}
	last := o.Date
	o.Source, o.Licence = "Eurostat, dataset prc_hicp_minr, 2025 = 100", "CC BY 4.0"
	if o.Values == nil {
		o.Labels, o.Values = map[string]string{}, map[string]map[string]map[string]f64s{}
	}
	want, places := map[string]bool{}, map[string]bool{}
	for _, c := range cfgs {
		want[hicpCode(c.Coicop)] = true
		for _, k := range c.Categories {
			want[hicpCode(c.coicop(k.Name))] = true
		}
		for p := range c.Countries {
			if countries[p].HICP {
				places[p] = true
			}
		}
	}
	due := last == "" || daysSince(last, today) >= 7
	for code := range want { // a new topic doesn't wait for next week
		due = due || o.Labels[code] == ""
	}
	if due {
		o.Date = today
	} else { // nor does a new country, or one that has never answered
		maps.DeleteFunc(places, func(p string, _ bool) bool { return len(o.Values[p]) > 0 })
	}
	if len(places) == 0 {
		return nil
	}
	got := 0
	for _, p := range slices.Sorted(maps.Keys(places)) {
		if err := f.wait(ctx, "ec.europa.eu", min(f.delay, 2*time.Second)); err != nil {
			return err
		}
		code, _, b, err := f.get(ctx, eurostat+"?lang=en&unit=I25&sinceTimePeriod=2023-01&geo="+p, nil, 50<<20)
		if err == nil && code != 200 {
			err = fmt.Errorf("HTTP %d", code)
		}
		if err == nil {
			err = o.readOfficial(p, b, want)
		}
		if err != nil {
			log.Printf("official prices for %s: %v", p, err)
			continue
		}
		got++
	}
	if got == 0 { // nothing new to keep, so ask again tomorrow
		return nil
	}
	return writeJSON(path, o)
}

// beside picks the official series for a market: one for the headline, and one
// for each category with a class of its own.
func (o *Official) beside(cfg *Config) (out []OfficialSeries) {
	names := []string{""}
	for _, k := range cfg.Categories {
		if k.Coicop != "" {
			names = append(names, k.Name)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(cfg.Countries)) {
		for _, name := range names {
			coicop := cfg.coicop(name)
			code := hicpCode(coicop)
			s := OfficialSeries{Country: p, Category: name, Coicop: coicop, Label: o.Labels[code]}
			years := o.Values[p][code]
			for _, y := range slices.Sorted(maps.Keys(years)) {
				for i, v := range years[y] {
					if v > 0 {
						s.Points = append(s.Points, OfficialPoint{fmt.Sprintf("%s-%02d", y, i+1), v})
					}
				}
			}
			if len(s.Points) > 0 {
				out = append(out, s)
			}
		}
	}
	return out
}
