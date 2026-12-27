// Open Price Index builds a price index by wandering web shops. See README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"log"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// The project's name, as used in downloads and when introducing ourselves.
const (
	title = "Open Price Index"
	slug  = "openpriceindex"
)

func main() {
	config := flag.String("config", "config", "folder with one file per topic")
	only := flag.String("only", "", "run one market, such as games-eu, instead of all")
	data := flag.String("data", "data", "where the markets' data lives")
	site := flag.String("site", "_site", "where to write the downloads, or empty to skip")
	crawl := flag.Duration("crawl", 70*time.Minute, "time limit for visiting shops, 0 to skip")
	hist := flag.Duration("history", 45*time.Minute, "time limit for reading Common Crawl, 0 to skip")
	check := flag.String("check", "", "fetch one product URL, print what is extracted, and exit")
	flag.Parse()
	if err := run(*config, *only, *data, *site, *check, *crawl, *hist); err != nil {
		log.Fatal(err)
	}
}

// run takes every market through each step together. They share one fetcher, so
// a shop that sells in several markets still gets one visitor at a time.
func run(config, only, data, site, check string, crawl, hist time.Duration) error {
	cfgs, err := loadMarkets(config, only)
	if err != nil {
		return err
	}
	agent := slug + "/0.2"
	if r := os.Getenv("GITHUB_REPOSITORY"); r != "" {
		agent += " (+https://github.com/" + r + ")" // lets shops see who we are
	}
	delay := 0.0
	for _, c := range cfgs {
		delay = max(delay, c.DelaySeconds)
	}
	f := newFetcher(agent, time.Duration(delay*float64(time.Second)), http.DefaultTransport)
	if check != "" {
		return checkURL(f, check)
	}
	today := time.Now().UTC().Format(time.DateOnly)
	var apps []*App
	var errs []error
	for _, c := range cfgs { // a market with unreadable data must not stop the others
		st, err := openStore(filepath.Join(data, c.Market), c, today)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Market, err))
			continue
		}
		apps = append(apps, &App{cfg: c, st: st, f: f, today: today, rng: seeded(today + c.Market)})
	}
	save := func() {
		for _, a := range apps {
			if err := a.st.save(); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", a.cfg.Market, err))
			}
		}
	}
	if crawl > 0 {
		llm := findLLM()
		for _, a := range apps {
			a.llm = llm
		}
		together(apps, 20*time.Minute, (*App).discover)
		together(apps, crawl, (*App).crawl)
		for _, a := range apps {
			a.markNetShops()
		}
		save()
		together(apps, 20*time.Minute, func(a *App, ctx context.Context) {
			a.sortProducts(ctx)
			a.matchProducts(ctx)
		})
		ctx, stop := context.WithTimeout(context.Background(), 3*time.Minute)
		if all, err := fxRates(ctx, f); err != nil {
			log.Printf("exchange rates: %v", err)
		} else {
			for _, a := range apps {
				a.st.FX = all.only(a.cfg.Countries)
			}
		}
		if err := updateOfficial(ctx, f, data, today, cfgs); err != nil {
			log.Printf("official prices: %v", err)
		}
		stop()
		save()
		worlds, err := bridge(apps, data)
		errs = append(errs, err)
		together(worlds, 20*time.Minute, (*App).matchProducts)
		for _, w := range worlds {
			errs = append(errs, w.saveMatches())
		}
	}
	if hist > 0 {
		// All history comes from one place, so the markets take turns, a different
		// one first each day. A turn is at least ten minutes, since a shop that is
		// cut off halfway must start over. That may leave no time for the last ones.
		end, first := time.Now().Add(hist), int(time.Now().Unix()/86400)*2
		for i := range apps {
			a := apps[(first+i)%len(apps)]
			ctx, stop := context.WithDeadline(context.Background(), end)
			if turn := max(10*time.Minute, time.Until(end)/time.Duration(len(apps)-i)); time.Until(end) > turn {
				stop()
				ctx, stop = context.WithTimeout(context.Background(), turn)
			}
			if err := a.backfill(ctx, 2*time.Second); err != nil && ctx.Err() == nil {
				a.logf("history paused: %v", err)
			}
			stop()
		}
		save()
	}
	if site != "" {
		type entry struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Topic    string `json:"topic"`
			Region   string `json:"region"`
			Products int    `json:"products"`
			Shops    int    `json:"shops,omitempty"`
			Prices   int    `json:"prices,omitempty"`
			Coicop   string `json:"coicop,omitempty"`
			Tax      string `json:"tax,omitempty"`
			Updated  string `json:"updated,omitempty"`
			World    bool   `json:"world,omitempty"` // compares regions, and has no index
		}
		var list []entry
		var health []MarketHealth
		var official Official
		errs = append(errs, readJSON(filepath.Join(data, "official.json"), &official))
		for _, a := range apps {
			out, mh, err := publish(a.cfg, a.st, &official, filepath.Join(site, a.cfg.Market), today)
			if err != nil {
				errs = append(errs, fmt.Errorf("publishing %s: %w", a.cfg.Market, err))
				continue
			}
			health = append(health, mh)
			list = append(list, entry{
				ID: a.cfg.Market, Name: a.cfg.title(), Topic: a.cfg.Name, Region: a.cfg.Region.Name,
				Products: out.Products, Shops: out.Shops, Prices: out.Prices,
				Coicop: out.Coicop, Tax: out.Tax, Updated: out.Updated,
			})
		}
		worlds, err := bridge(apps, data)
		errs = append(errs, err)
		for _, w := range worlds {
			if err := w.publishWorld(filepath.Join(site, w.cfg.Market)); err != nil {
				errs = append(errs, fmt.Errorf("publishing %s: %w", w.cfg.Market, err))
				continue
			}
			list = append(list, entry{
				ID: w.cfg.Market, Name: w.cfg.title(), Topic: w.cfg.Name, Region: w.cfg.Region.Name,
				Coicop: w.cfg.Coicop, Updated: today, World: true,
			})
		}
		slices.SortFunc(list, func(a, b entry) int { return strings.Compare(a.Name, b.Name) })
		b, err := json.Marshal(list)
		errs = append(errs, err, writeFile(filepath.Join(site, "markets.json"), b))
		slices.SortFunc(health, func(a, b MarketHealth) int { return strings.Compare(a.Market, b.Market) })
		hb, err := json.Marshal(HealthReport{Updated: today, Markets: health})
		errs = append(errs, err, writeFile(filepath.Join(site, "health.json"), hb), writeStepSummary(formatHealth(health, today)))
	}
	return errors.Join(errs...)
}

// together runs one step for every market at once, within a shared time limit.
func together(apps []*App, limit time.Duration, step func(*App, context.Context)) {
	ctx, stop := context.WithTimeout(context.Background(), limit)
	defer stop()
	var wg sync.WaitGroup
	for _, a := range apps {
		wg.Go(func() { step(a, ctx) })
	}
	wg.Wait()
}

func (a *App) logf(format string, args ...any) {
	log.Printf("["+a.cfg.Market+"] "+format, args...)
}

// findLLM prefers a subscription token, then an API key, then no model at all.
func findLLM() *LLM {
	if token := os.Getenv("CLAUDE_CODE_OAUTH_TOKEN"); token != "" {
		if cli, err := exec.LookPath("claude"); err == nil {
			log.Print("models: Claude Code with a subscription token")
			return &LLM{cli: cli, token: token, slots: make(chan struct{}, 6)}
		}
		log.Print("CLAUDE_CODE_OAUTH_TOKEN is set but claude is not installed")
	}
	if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
		log.Print("models: API key")
		return &LLM{slots: make(chan struct{}, 4), url: "https://api.anthropic.com", key: key, client: &http.Client{Timeout: 5 * time.Minute}}
	}
	log.Print("models: none, so no discovery, rule learning or sorting")
	return nil
}

func seeded(today string) func(string) *rand.Rand {
	return func(host string) *rand.Rand {
		h := fnv.New64a()
		h.Write([]byte(today + host))
		return rand.New(rand.NewPCG(h.Sum64(), 1))
	}
}

func publish(cfg *Config, st *Store, official *Official, dir, today string) (Output, MarketHealth, error) {
	obs, err := st.observations()
	if err != nil {
		return Output{}, MarketHealth{}, err
	}
	obs = st.withTax(cfg, obs, today)
	out := Output{Name: cfg.title(), Topic: cfg.Topic, Tax: cfg.Tax, Coicop: cfg.Coicop, Updated: today, Official: official.beside(cfg)}
	hosts := map[string]bool{}
	for _, p := range st.Products {
		if p.Retired == "" && p.Category != unsorted {
			out.Products++
			hosts[p.Host] = true
		}
	}
	out.Shops = len(hosts)
	counted := map[string]bool{}
	for _, p := range st.Products {
		for _, v := range p.Variants {
			counted[p.VID(v)] = p.Category != excluded
		}
	}
	for _, o := range obs {
		if counted[o.ID] && !o.made {
			out.Prices++
		}
	}
	out.Series, out.Movers = buildIndex(cfg, st.Products, obs, today)
	net, _ := buildIndex(cfg, st.Products, untaxed(obs), today)
	for i, s := range net { // without a change of rates the two are the same
		for j, p := range s.Points {
			if math.Abs(p.Value-out.Series[i].Points[j].Value) > .02 {
				out.Net = net
			}
		}
	}
	for _, w := range append(replay(cfg, st.Products, obs, out.Series, today), lockstep(st.Products, obs)...) {
		cfg.warn("%s", w)
	}
	mh := marketHealth(cfg, st, obs, out.Series, today)
	b, err := json.Marshal(out)
	if err != nil {
		return Output{}, MarketHealth{}, err
	}
	if err := writeFile(filepath.Join(dir, "index.json"), b); err != nil {
		return Output{}, MarketHealth{}, err
	}
	if err := writeDataset(dir, filepath.Base(dir), today, cfg, st, obs, out.Series, net); err != nil {
		return Output{}, MarketHealth{}, err
	}
	return out, mh, writeSearch(dir, buildCompare(cfg, st, obs, today), obs)
}

func checkURL(f *Fetcher, raw string) error {
	rest, ok := strings.CutPrefix(raw, "https://")
	host, path, _ := strings.Cut(rest, "/")
	if !ok || host == "" {
		return fmt.Errorf("want an https:// URL")
	}
	body, final, err := f.page(context.Background(), &Shop{Host: host, Country: "US"}, "/"+path)
	if err != nil {
		return err
	}
	p := extract(body, final, nil)
	if p == nil {
		return fmt.Errorf("no product data found, this shop would need a learned rule")
	}
	b, _ := json.MarshalIndent(p, "", "  ")
	fmt.Println(string(b))
	return nil
}
