package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

type Category struct {
	Name   string  `json:"name"`
	Coicop string  `json:"coicop"` // only where it differs from the market's
	Weight float64 `json:"weight"`
	Match  string  `json:"match"`
	VAT    string  `json:"vat"` // kind of goods, where they have their own VAT rate
	re     *regexp.Regexp
}

// Region is where a topic is followed. Topic and region together are a market.
type Region struct {
	Name        string            `json:"name"`
	Countries   map[string]string `json:"countries"` // country -> currency
	Tax         string            `json:"tax"`       // how shops there show prices, such as "including VAT"
	Seeds       []Shop            `json:"seeds"`
	TargetShops int               `json:"target_shops"`
}

// rawRegion decodes a region from JSON, accepting countries as either a list of
// ISO codes (whose currencies come from countries.go) or a country -> currency map.
// Kept separate from Region so its UnmarshalJSON is not promoted onto Config.
type rawRegion Region

func (r *rawRegion) UnmarshalJSON(b []byte) error {
	var raw struct {
		Name        string          `json:"name"`
		Countries   json.RawMessage `json:"countries"`
		Tax         string          `json:"tax"`
		Seeds       []Shop          `json:"seeds"`
		TargetShops int             `json:"target_shops"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	r.Name, r.Tax, r.Seeds, r.TargetShops = raw.Name, raw.Tax, raw.Seeds, raw.TargetShops
	if len(raw.Countries) == 0 || string(raw.Countries) == "null" {
		return nil
	}
	var list []string
	if json.Unmarshal(raw.Countries, &list) == nil {
		r.Countries = make(map[string]string, len(list))
		for _, code := range list {
			c, ok := countries[code]
			if !ok {
				return fmt.Errorf("unknown country %q", code)
			}
			r.Countries[code] = c.Currency
		}
		return nil
	}
	return json.Unmarshal(raw.Countries, &r.Countries)
}

func mergeRegion(base, over Region) Region {
	out := base
	if over.Name != "" {
		out.Name = over.Name
	}
	if over.Countries != nil {
		out.Countries = over.Countries
	}
	if over.Tax != "" {
		out.Tax = over.Tax
	}
	if over.Seeds != nil {
		out.Seeds = over.Seeds
	}
	if over.TargetShops != 0 {
		out.TargetShops = over.TargetShops
	}
	out.Countries = maps.Clone(out.Countries)
	out.Seeds = slices.Clone(out.Seeds)
	return out
}

type Config struct {
	Market string `json:"-"` // such as games-eu
	Region `json:"-"`

	Name            string               `json:"name"`
	Topic           string               `json:"topic"`
	Coicop          string               `json:"coicop"` // COICOP 2018 sub-class
	Regions         map[string]rawRegion `json:"regions"`
	PerShopCategory int                  `json:"per_shop_category"`
	ExplorePages    int                  `json:"explore_pages"`
	DelaySeconds    float64              `json:"delay_seconds"`
	MinProducts     int                  `json:"min_products"`
	MinShops        int                  `json:"min_shops"`
	BackfillCrawls  int                  `json:"backfill_crawls"`
	SmallModel      string               `json:"small_model"`
	SearchModels    []string             `json:"search_models"`
	Categories      []Category           `json:"categories"`
	Exclude         string               `json:"exclude"`  // names to leave out of this market
	Ignore          []string             `json:"ignore"`   // words that say nothing about which product it is
	Traits          map[string]string    `json:"traits"`   // name -> pattern; variants must agree on all of them to match
	Contents        bool                 `json:"contents"` // sold by weight or volume, so read "12 kg" as a pack size

	regionOf map[string]string // country -> market, where regions are compared
	exclude  *regexp.Regexp
	traits   map[string]*regexp.Regexp
}

func (c *Config) title() string { return c.Name + ", " + c.Region.Name }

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
	Read     string `json:"read,omitempty"`     // last day all its products were revisited
	Net      bool   `json:"net,omitempty"`      // shows prices without VAT
	Refusals int    `json:"refusals,omitempty"` // consecutive runs turned away
	DryRuns  int    `json:"dry_runs,omitempty"` // runs without finding any product
	Query    string `json:"query,omitempty"`    // added to every URL, such as country=CA
	Rule     *Rule  `json:"rule,omitempty"`
	Learned  string `json:"learned,omitempty"` // last time a model was asked for a rule
}

// Variant is one buyable version of a product: a size, colour or pack.
type Variant struct {
	Key   string `json:"k"`
	Label string `json:"l,omitempty"`
	SKU   string `json:"sku,omitempty"`
	MPN   string `json:"mpn,omitempty"`
	GTIN  string `json:"gtin,omitempty"`
	Cond  string `json:"cond,omitempty"` // used, refurbished or open box; empty for new
	Gone  bool   `json:"gone,omitempty"` // not on the page at the last visit
}

// Product is one page in one shop.
type Product struct {
	Host     string    `json:"host"`
	Path     string    `json:"path"`
	Name     string    `json:"name"`
	Brand    string    `json:"brand,omitempty"`
	Category string    `json:"category"`
	Country  string    `json:"country"`
	Currency string    `json:"currency"`
	Added    string    `json:"added"`
	New      bool      `json:"new,omitempty"` // category is a guess that no model has checked
	Misses   int       `json:"misses,omitempty"`
	Retired  string    `json:"retired,omitempty"`
	Variants []Variant `json:"variants"`
}

func (p *Product) ID() string           { return p.Host + p.Path }
func (p *Product) VID(v Variant) string { return p.Host + p.Path + "#" + v.Key }

type Obs struct {
	Date     string  `json:"d"`
	ID       string  `json:"id"`
	Price    float64 `json:"p"`
	Currency string  `json:"c"`
	Qty      float64 `json:"q,omitempty"` // pack size, so shrinking packs count as price rises
	Unit     string  `json:"u,omitempty"`
	Out      bool    `json:"out,omitempty"`
	Src      string  `json:"s,omitempty"` // "cc" for Common Crawl, empty for live

	Net  float64 `json:"-"` // without tax; see withTax
	Tax  float64 `json:"-"` // percent
	Calc bool    `json:"-"` // the shop shows Net, and we added the tax
	made bool    // repeated on the day of a tax change
}

type Store struct {
	Dir      string
	Shops    []*Shop
	Products []*Product
	Backfill map[string]bool // "crawl host" pairs already finished
	Meta     map[string]string
	Matches  map[string][][2]string // "page|page" to variant pairs a model found equal
	FX       FX
	obsKeys  map[string]bool
	last     map[string][2]Obs // previous in-stock price (live or cc) and newest live price by variant
	newObs   []Obs
}

// loadMarkets reads every topic in a folder and returns one config per market,
// or only the one asked for. Shared region defaults may live in regions.json.
func loadMarkets(dir, only string) ([]*Config, error) {
	defaults := map[string]rawRegion{}
	if err := readJSON(filepath.Join(dir, "regions.json"), &defaults); err != nil {
		return nil, err
	}
	files, err := filepath.Glob(dir + "/*.json")
	if err != nil {
		return nil, err
	}
	var out []*Config
	for _, f := range files {
		if filepath.Base(f) == "regions.json" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		topic := strings.TrimSuffix(filepath.Base(f), ".json")
		var regions struct{ Regions map[string]rawRegion }
		if err := json.Unmarshal(b, &regions); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		for _, id := range slices.Sorted(maps.Keys(regions.Regions)) {
			if only != "" && only != topic+"-"+id {
				continue
			}
			c := &Config{PerShopCategory: 8, ExplorePages: 100, DelaySeconds: 10, MinProducts: 30, MinShops: 3, BackfillCrawls: 36,
				SmallModel: "claude-haiku-5-5", SearchModels: []string{"claude-haiku-5-5", "claude-opus-5-6"}}
			if err := json.Unmarshal(b, c); err != nil {
				return nil, fmt.Errorf("%s: %w", f, err)
			}
			c.Market, c.Region = topic+"-"+id, mergeRegion(Region(defaults[id]), Region(c.Regions[id]))
			if err := c.compile(); err != nil {
				return nil, fmt.Errorf("%s: %w", f, err)
			}
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no market %q in %s", only, dir)
	}
	return out, nil
}

func (c *Config) compile() (err error) {
	for i := range c.Categories {
		if c.Categories[i].re, err = regexp.Compile("(?i)" + c.Categories[i].Match); err != nil {
			return fmt.Errorf("category %s: %w", c.Categories[i].Name, err)
		}
	}
	if c.Exclude != "" {
		if c.exclude, err = regexp.Compile("(?i)" + c.Exclude); err != nil {
			return fmt.Errorf("exclude: %w", err)
		}
	}
	c.traits = map[string]*regexp.Regexp{}
	for name, p := range c.Traits {
		if c.traits[name], err = regexp.Compile("(?i)" + p); err != nil {
			return fmt.Errorf("trait %s: %w", name, err)
		}
	}
	return nil
}

var folder = strings.NewReplacer(
	"à", "a", "á", "a", "â", "a", "ã", "a", "ä", "a", "å", "a", "ā", "a", "ă", "a", "ą", "a",
	"À", "A", "Á", "A", "Â", "A", "Ã", "A", "Ä", "A", "Å", "A", "Ā", "A", "Ă", "A", "Ą", "A",
	"æ", "ae", "Æ", "AE", "œ", "oe", "Œ", "OE", "ß", "ss",
	"ç", "c", "ć", "c", "č", "c", "Ç", "C", "Ć", "C", "Č", "C",
	"ď", "d", "đ", "d", "Ď", "D", "Đ", "D",
	"è", "e", "é", "e", "ê", "e", "ë", "e", "ę", "e", "ě", "e",
	"È", "E", "É", "E", "Ê", "E", "Ë", "E", "Ę", "E", "Ě", "E",
	"ì", "i", "í", "i", "î", "i", "ï", "i", "Ì", "I", "Í", "I", "Î", "I", "Ï", "I",
	"ł", "l", "Ł", "L",
	"ñ", "n", "ń", "n", "ň", "n", "Ñ", "N", "Ń", "N", "Ň", "N",
	"ò", "o", "ó", "o", "ô", "o", "õ", "o", "ö", "o", "ø", "o", "ő", "o",
	"Ò", "O", "Ó", "O", "Ô", "O", "Õ", "O", "Ö", "O", "Ø", "O", "Ő", "O",
	"ř", "r", "Ř", "R",
	"ś", "s", "š", "s", "ş", "s", "ș", "s", "Ś", "S", "Š", "S", "Ş", "S", "Ș", "S",
	"ť", "t", "ţ", "t", "ț", "t", "Ť", "T", "Ţ", "T", "Ț", "T",
	"ù", "u", "ú", "u", "û", "u", "ü", "u", "ů", "u", "ű", "u",
	"Ù", "U", "Ú", "U", "Û", "U", "Ü", "U", "Ů", "U", "Ű", "U",
	"ý", "y", "ÿ", "y", "Ý", "Y", "Ÿ", "Y",
	"ź", "z", "ż", "z", "ž", "z", "Ź", "Z", "Ż", "Z", "Ž", "Z",
)

// fold drops accents, so that patterns can be plain ASCII and also match
// addresses, where shops usually write "hundbadd" for "hundbädd".
func fold(s string) string { return folder.Replace(s) }

// traitsOf lists what a name says about, say, platform and edition.
func (c *Config) traitsOf(name string) string {
	var got []string
	for t, re := range c.traits {
		if re.MatchString(fold(name)) {
			got = append(got, t)
		}
	}
	sort.Strings(got)
	return strings.Join(got, " ")
}

// classify is first match wins on names. On URLs, where "rods-reels" is
// common, it only answers when exactly one category matches.
// onTopic tells whether an address mentions any of the categories.
func (c *Config) onTopic(path string) bool {
	path = fold(strings.NewReplacer("-", " ", "/", " ", "_", " ", ".", " ").Replace(path))
	return slices.ContainsFunc(c.Categories, func(k Category) bool { return k.re.MatchString(path) })
}

// shelf is the category an address names, if any.
func (c *Config) shelf(path string) string {
	return c.classify(strings.NewReplacer("-", " ", "/", " ", "_", " ", ".", " ").Replace(path), "")
}

func (c *Config) classify(name, foundOn string) string {
	for _, k := range c.Categories {
		if k.re.MatchString(fold(name)) {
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
	s := &Store{Dir: dir, Backfill: map[string]bool{}, Meta: map[string]string{}, obsKeys: map[string]bool{},
		Matches: map[string][][2]string{}, last: map[string][2]Obs{}}
	if err := readJSON(dir+"/shops.json", &s.Shops); err != nil {
		return nil, err
	}
	if err := readJSON(dir+"/backfill.json", &s.Backfill); err != nil {
		return nil, err
	}
	if err := readJSON(dir+"/meta.json", &s.Meta); err != nil {
		return nil, err
	}
	if err := readJSON(dir+"/matches.json", &s.Matches); err != nil {
		return nil, err
	}
	if err := readJSON(dir+"/fx.json", &s.FX); err != nil {
		return nil, err
	}
	var err error
	if s.Products, err = readLines[*Product](dir + "/products.jsonl"); err != nil {
		return nil, err
	}
	// Shelves, and pages for other countries, that an earlier version took for products.
	s.Products = slices.DeleteFunc(s.Products, func(p *Product) bool { return shelfRe.MatchString(p.Path) || foreign(p.Country, p.Path) })
	for _, seed := range cfg.Seeds {
		s.addShop(cfg, seed.Host, seed.Country, today)
	}
	obs, err := s.observations()
	if err != nil {
		return nil, err
	}
	for _, o := range obs {
		s.note(o)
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

func (s *Store) note(o Obs) {
	s.obsKeys[o.Date+o.ID] = true
	p := s.last[o.ID]
	if o.Src == "" {
		if p[1].ID != "" && !p[1].Out {
			p[0] = p[1]
		}
		p[1] = o
		s.last[o.ID] = p
		return
	}
	// Remember the latest archived in-stock price before the first live one so
	// observe confirms a >3x jump from Common Crawl on the next live crawl.
	if !o.Out && (p[1].ID == "" || o.Date < p[1].Date) && o.Date >= p[0].Date {
		p[0] = o
		s.last[o.ID] = p
	}
}

// observe stores a live price only when something changed, plus a sign of life
// every 30 days. A suspicious jump is stored twice, since the index wants it
// confirmed. Without this, every variant every day would swamp the repo.
func (s *Store) observe(o Obs) {
	if s.obsKeys[o.Date+o.ID] {
		return
	}
	if prev, l := s.last[o.ID][0], s.last[o.ID][1]; o.Src == "" && l.ID != "" {
		same := o
		same.Date = l.Date
		carry := liveCarry
		if prev.Src == "cc" {
			carry = histCarry
		}
		unconfirmed := prev.ID != "" && !prev.Out && !l.Out &&
			daysSince(prev.Date, l.Date) <= carry &&
			prev.Currency == l.Currency && prev.Unit == l.Unit &&
			prev.Price > 0 && l.Price > 0 &&
			isJump(unitPrice(l)/unitPrice(prev)) && isJump(l.Price/prev.Price)
		if same == l && !unconfirmed && daysSince(l.Date, o.Date) < 30 {
			return
		}
	}
	s.note(o)
	s.newObs = append(s.newObs, o)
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
		writeJSON(s.Dir+"/matches.json", s.Matches),
		writeJSON(s.Dir+"/fx.json", s.FX),
		writeJSON(s.Dir+"/meta.json", s.Meta))
}
