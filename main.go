// Pricewalk builds a price index by wandering web shops. See README.md.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	cfgPath := flag.String("config", "config/fishing-na.json", "market to run")
	data := flag.String("data", "data", "where the markets' data lives")
	site := flag.String("site", "_site", "where to write the web page")
	crawl := flag.Duration("crawl", 70*time.Minute, "time limit for visiting shops, 0 to skip")
	hist := flag.Duration("history", 25*time.Minute, "time limit for reading Common Crawl, 0 to skip")
	check := flag.String("check", "", "fetch one product URL, print what is extracted, and exit")
	flag.Parse()
	if err := run(*cfgPath, *data, *site, *check, *crawl, *hist); err != nil {
		log.Fatal(err)
	}
}

func run(cfgPath, data, site, check string, crawl, hist time.Duration) error {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return err
	}
	market := strings.TrimSuffix(filepath.Base(cfgPath), ".json")
	today := time.Now().UTC().Format(time.DateOnly)

	agent := "pricewalk/0.1"
	if r := os.Getenv("GITHUB_REPOSITORY"); r != "" {
		agent += " (+https://github.com/" + r + ")" // lets shops see who we are
	}
	f := newFetcher(agent, time.Duration(cfg.DelaySeconds*float64(time.Second)), http.DefaultTransport)
	if check != "" {
		return checkURL(f, check)
	}
	st, err := openStore(filepath.Join(data, market), cfg, today)
	if err != nil {
		return err
	}
	a := &App{cfg: cfg, st: st, f: f, today: today, rng: seeded(today)}
	a.llm = findLLM()
	if crawl > 0 {
		ctx, stop := context.WithTimeout(context.Background(), 8*time.Minute)
		a.discover(ctx)
		stop()
		ctx, stop = context.WithTimeout(context.Background(), crawl)
		a.crawl(ctx)
		stop()
		ctx, stop = context.WithTimeout(context.Background(), 5*time.Minute)
		a.sortProducts(ctx)
		stop()
		ctx, stop = context.WithTimeout(context.Background(), 10*time.Minute)
		a.matchProducts(ctx)
		a.fx(ctx)
		stop()
		if err := st.save(); err != nil {
			return err
		}
	}
	if hist > 0 {
		ctx, stop := context.WithTimeout(context.Background(), hist)
		if err := a.backfill(ctx, 2*time.Second); err != nil {
			log.Printf("history paused, continues next run: %v", err)
		}
		stop()
	}
	if err := st.save(); err != nil {
		return err
	}
	return publish(cfg, st, filepath.Join(site, market), today)
}

// findLLM prefers a subscription token, then an API key, then no model at all.
func findLLM() *LLM {
	if token := os.Getenv("CLAUDE_CODE_OAUTH_TOKEN"); token != "" {
		if cli, err := exec.LookPath("claude"); err == nil {
			log.Print("models: Claude Code with a subscription token")
			return &LLM{cli: cli, token: token}
		}
		log.Print("CLAUDE_CODE_OAUTH_TOKEN is set but claude is not installed")
	}
	if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
		log.Print("models: API key")
		return &LLM{url: "https://api.anthropic.com", key: key, client: &http.Client{Timeout: 5 * time.Minute}}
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

func publish(cfg *Config, st *Store, dir, today string) error {
	obs, err := st.observations()
	if err != nil {
		return err
	}
	out := Output{Topic: cfg.Topic, Coicop: cfg.Coicop, Updated: today}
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
		if counted[o.ID] {
			out.Prices++
		}
	}
	out.Series, out.Movers = buildIndex(cfg, st.Products, obs, today)
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(dir, "index.json"), b); err != nil {
		return err
	}
	if err := writeDataset(dir, filepath.Base(dir), today, cfg, st, obs, out.Series); err != nil {
		return err
	}
	return writeSearch(dir, buildCompare(cfg, st, obs, today), obs)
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
