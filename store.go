package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type Category struct {
	Name   string  `json:"name"`
	Weight float64 `json:"weight"`
	Match  string  `json:"match"`
	re     *regexp.Regexp
}

type Config struct {
	Topic           string            `json:"topic"`
	Countries       map[string]string `json:"countries"` // country -> currency
	Seeds           []Shop            `json:"seeds"`
	TargetShops     int               `json:"target_shops"`
	PerShopCategory int               `json:"per_shop_category"`
	ExplorePages    int               `json:"explore_pages"`
	DelaySeconds    float64           `json:"delay_seconds"`
	MinProducts     int               `json:"min_products"`
	BackfillCrawls  int               `json:"backfill_crawls"`
	SmallModel      string            `json:"small_model"`
	SearchModels    []string          `json:"search_models"`
	Categories      []Category        `json:"categories"`
}

// Rule is a scraper written once by a model, then reused for free.
type Rule struct {
	PriceRe string `json:"price_re"` // one capture group: the price
	URLRe   string `json:"url_re"`   // matches product paths, not listings
}

type Shop struct {
	Host     string `json:"host"`
	Country  string `json:"country"`
	Currency string `json:"currency,omitempty"`
	Status   string `json:"status,omitempty"` // active | refused | rejected
	Added    string `json:"added,omitempty"`
	Refusals int    `json:"refusals,omitempty"` // consecutive runs turned away
	DryRuns  int    `json:"dry_runs,omitempty"` // runs without finding any product
	Rule     *Rule  `json:"rule,omitempty"`
	Learned  string `json:"learned,omitempty"` // last time a model was asked for a rule
}

type Product struct {
	Host     string `json:"host"`
	Path     string `json:"path"`
	Variant  string `json:"variant"` // which offer on the page we follow
	Name     string `json:"name"`
	Brand    string `json:"brand,omitempty"`
	GTIN     string `json:"gtin,omitempty"`
	Category string `json:"category"`
	Country  string `json:"country"`
	Currency string `json:"currency"`
	Added    string `json:"added"`
	Misses   int    `json:"misses,omitempty"`
	Retired  string `json:"retired,omitempty"`
}

func (p *Product) ID() string { return p.Host + p.Path + "#" + p.Variant }

type Obs struct {
	Date     string  `json:"d"`
	ID       string  `json:"id"`
	Price    float64 `json:"p"`
	Currency string  `json:"c"`
	Qty      float64 `json:"q,omitempty"` // pack size, so shrinking packs count as price rises
	Unit     string  `json:"u,omitempty"`
	Out      bool    `json:"out,omitempty"`
	Src      string  `json:"s,omitempty"` // "cc" for Common Crawl, empty for live
}

type Store struct {
	Dir      string
	Shops    []*Shop
	Products []*Product
	Backfill map[string]bool // "crawl host" pairs already finished
	Meta     map[string]string
	obsKeys  map[string]bool
	newObs   []Obs
}

func loadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for i := range c.Categories {
		re, err := regexp.Compile("(?i)" + c.Categories[i].Match)
		if err != nil {
			return nil, fmt.Errorf("category %s: %w", c.Categories[i].Name, err)
		}
		c.Categories[i].re = re
	}
	return c, nil
}

// classify is first match wins on names. On URLs, where "rods-reels" is
// common, it only answers when exactly one category matches.
func (c *Config) classify(name, foundOn string) string {
	for _, k := range c.Categories {
		if k.re.MatchString(name) {
			return k.Name
		}
	}
	got := ""
	path := strings.NewReplacer("-", " ", "/", " ", "_", " ", ".", " ").Replace(foundOn)
	for _, k := range c.Categories {
		if k.re.MatchString(path) {
			if got != "" {
				return unsorted
			}
			got = k.Name
		}
	}
	if got == "" {
		return unsorted
	}
	return got
}

const (
	unsorted = "unsorted"
	excluded = "excluded"
)

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return writeFile(path, append(b, '\n'))
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", b, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func readLines[T any](path string) ([]T, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ {
		var v T
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, n, err)
		}
		out = append(out, v)
	}
	return out, sc.Err()
}

func openStore(dir string, cfg *Config, today string) (*Store, error) {
	s := &Store{Dir: dir, Backfill: map[string]bool{}, Meta: map[string]string{}, obsKeys: map[string]bool{}}
	if err := readJSON(dir+"/shops.json", &s.Shops); err != nil {
		return nil, err
	}
	if err := readJSON(dir+"/backfill.json", &s.Backfill); err != nil {
		return nil, err
	}
	if err := readJSON(dir+"/meta.json", &s.Meta); err != nil {
		return nil, err
	}
	var err error
	if s.Products, err = readLines[*Product](dir + "/products.jsonl"); err != nil {
		return nil, err
	}
	for _, seed := range cfg.Seeds {
		s.addShop(cfg, seed.Host, seed.Country, today)
	}
	obs, err := s.observations()
	if err != nil {
		return nil, err
	}
	for _, o := range obs {
		s.obsKeys[o.Date+o.ID] = true
	}
	return s, nil
}

func (s *Store) addShop(cfg *Config, host, country, today string) bool {
	cur, ok := cfg.Countries[country]
	if !ok {
		return false
	}
	for _, h := range s.Shops {
		if bareHost(h.Host) == bareHost(host) {
			return false
		}
	}
	s.Shops = append(s.Shops, &Shop{Host: host, Country: country, Currency: cur, Status: "active", Added: today})
	return true
}

// observe records at most one price per product and day.
func (s *Store) observe(o Obs) {
	if k := o.Date + o.ID; !s.obsKeys[k] {
		s.obsKeys[k] = true
		s.newObs = append(s.newObs, o)
	}
}

func (s *Store) observations() ([]Obs, error) {
	files, _ := filepath.Glob(s.Dir + "/prices/*.jsonl")
	var all []Obs
	for _, f := range files {
		o, err := readLines[Obs](f)
		if err != nil {
			return nil, err
		}
		all = append(all, o...)
	}
	all = append(all, s.newObs...)
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Date != all[j].Date {
			return all[i].Date < all[j].Date
		}
		return all[i].ID < all[j].ID
	})
	return all, nil
}

func (s *Store) save() error {
	sort.SliceStable(s.Products, func(i, j int) bool { return s.Products[i].ID() < s.Products[j].ID() })
	var b strings.Builder
	for _, p := range s.Products {
		j, _ := json.Marshal(p)
		b.Write(j)
		b.WriteByte('\n')
	}
	if err := writeFile(s.Dir+"/products.jsonl", []byte(b.String())); err != nil {
		return err
	}
	months := map[string][]byte{}
	for _, o := range s.newObs {
		j, _ := json.Marshal(o)
		months[o.Date[:7]] = append(append(months[o.Date[:7]], j...), '\n')
	}
	for m, add := range months {
		path := s.Dir + "/prices/" + m + ".jsonl"
		old, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := writeFile(path, append(old, add...)); err != nil {
			return err
		}
	}
	s.newObs = nil
	return errors.Join(
		writeJSON(s.Dir+"/shops.json", s.Shops),
		writeJSON(s.Dir+"/backfill.json", s.Backfill),
		writeJSON(s.Dir+"/meta.json", s.Meta))
}
