package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var errRefused = errors.New("shop refused us")
var errGone = errors.New("page gone")
var errRobots = errors.New("disallowed by robots.txt")

type Fetcher struct {
	client   *http.Client
	pause    time.Duration // before trying again to reach a shop
	agent    string
	delay    time.Duration
	mu       sync.Mutex
	next     map[string]time.Time
	robots   map[string]*Robots
	closed   map[string]bool // hosts that turned us away in this run
	sitemaps map[string]*sitemap
}

func newFetcher(agent string, delay time.Duration, rt http.RoundTripper) *Fetcher {
	return &Fetcher{
		agent: agent, delay: delay, next: map[string]time.Time{}, robots: map[string]*Robots{}, closed: map[string]bool{}, sitemaps: map[string]*sitemap{},
		pause: 20 * time.Second,
		client: &http.Client{Transport: rt, Timeout: 40 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > 5 || bareHost(r.URL.Host) != bareHost(via[0].URL.Host) {
				return errors.New("redirected off site")
			}
			return nil
		}},
	}
}

func bareHost(h string) string {
	return strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(h), "www."), ":443")
}

var localeRe = regexp.MustCompile(`(?i)^/([a-z]{2})(?:([-_/])([a-z]{2}))?(?:/|$)`)

const locales = " en fr de sv se no nb nn da dk fi nl be it es pt pl cs cz sk hu at ch uk gb us ca ie eu au nz jp ee et lv lt gr ro bg hr si sl "

// foreign spots the parts of a shop meant for other countries or languages, such
// as /en/ in a German shop, or /de-de/ or /ee/et/ in an Austrian one. They repeat the same
// products, or show another country's prices and VAT.
func foreign(country, path string) bool {
	m := localeRe.FindStringSubmatch(path)
	if m == nil {
		return false
	}
	own := countries[country].Locales
	a, b := strings.ToLower(m[1]), strings.ToLower(m[3])
	if m[2] == "/" && !strings.Contains(locales, " "+a+" ") {
		return false // a shelf such as /tv/us/
	}
	for _, x := range []string{a, b} {
		x = " " + x + " "
		if x != "  " && strings.Contains(locales, x) && !strings.Contains(own, x) {
			return true
		}
	}
	if b != "" && strings.Contains(locales, " "+a+" ") && strings.Contains(locales, " "+b+" ") {
		code := strings.ToLower(country)
		isOwn := func(s string) bool { return s == code || country == "GB" && s == "uk" }
		if !isOwn(a) && !isOwn(b) {
			return true
		}
	}
	return false
}

// wait spaces out requests to one host.
func (f *Fetcher) wait(ctx context.Context, host string, d time.Duration) error {
	f.mu.Lock()
	at := f.next[host]
	if now := time.Now(); at.Before(now) {
		at = now
	}
	f.next[host] = at.Add(d)
	f.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(at)):
		return ctx.Err()
	}
}

// unreached tells whether a request failed before it got to the shop.
func unreached(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

func (f *Fetcher) get(ctx context.Context, u string, hdr map[string]string, limit int64) (int, *url.URL, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("User-Agent", f.agent)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := f.client.Do(req)
	// Hundreds of shops are looked up at once when a run starts, and some of
	// those lookups fail. That is our trouble, so ask again before giving up.
	for i := 1; i <= 2 && unreached(err) && ctx.Err() == nil; i++ {
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(i) * f.pause):
			res, err = f.client.Do(req)
		}
	}
	if err != nil {
		return 0, nil, nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, limit))
	return res.StatusCode, res.Request.URL, b, err
}

func (f *Fetcher) size(ctx context.Context, u string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, "HEAD", u, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", f.agent)
	req.Header.Set("Accept-Encoding", "identity")
	res, err := f.client.Do(req)
	if err != nil {
		return 0, err
	}
	res.Body.Close()
	if res.StatusCode != 200 || res.ContentLength <= 0 {
		return 0, fmt.Errorf("size of %s: HTTP %d", u, res.StatusCode)
	}
	return res.ContentLength, nil
}

// robotsFor reads a shop's rules once per run. No answer means no visit.
func (f *Fetcher) robotsFor(ctx context.Context, host string) (*Robots, error) {
	f.mu.Lock()
	r := f.robots[host]
	f.mu.Unlock()
	if r != nil {
		return r, nil
	}
	code, _, b, err := f.get(ctx, "https://"+host+"/robots.txt", nil, 1<<20)
	switch {
	case err != nil:
		return nil, err
	case code == 200:
		r = parseRobots(string(b), slug)
	case code == 404 || code == 410:
		r = &Robots{}
	default:
		return nil, fmt.Errorf("%w (robots.txt: HTTP %d)", errRefused, code)
	}
	f.mu.Lock()
	f.robots[host] = r
	f.mu.Unlock()
	return r, nil
}

// page fetches one shop page, politely.
func (f *Fetcher) page(ctx context.Context, s *Shop, path string) (string, string, error) {
	f.mu.Lock()
	closed := f.closed[s.Host]
	f.mu.Unlock()
	if closed { // another market asked already
		return "", "", errRefused
	}
	body, final, err := f.visit(ctx, s, path)
	if errors.Is(err, errRefused) {
		f.mu.Lock()
		f.closed[s.Host] = true
		f.mu.Unlock()
	}
	return body, final, err
}

// language asks for what a local shopper would read.
func language(country string) string {
	if l := countries[country].Language; l != "" {
		return l
	}
	return "en-" + country + ",en;q=0.8"
}

func (f *Fetcher) visit(ctx context.Context, s *Shop, path string) (string, string, error) {
	rb, err := f.robotsFor(ctx, s.Host)
	if err != nil {
		return "", "", err
	}
	if !rb.allowed(path) {
		return "", "", errRobots
	}
	if err := f.wait(ctx, s.Host, max(f.delay, rb.delay)); err != nil {
		return "", "", err
	}
	u := "https://" + s.Host + path
	if s.Query != "" {
		if u += "?" + s.Query; !rb.allowed(path + "?" + s.Query) {
			return "", "", errRobots
		}
	}
	code, final, b, err := f.get(ctx, u, map[string]string{
		"Accept": "text/html", "Accept-Language": language(s.Country)}, 6<<20)
	if err != nil {
		return "", "", err
	}
	switch code {
	case 200:
		p := cleanPath(final)
		if !rb.allowed(p) {
			return "", "", errRobots
		}
		return string(b), p, nil
	case 404, 410:
		return "", "", errGone
	case 401, 403, 429, 503:
		return "", "", fmt.Errorf("%w (HTTP %d)", errRefused, code)
	}
	return "", "", fmt.Errorf("HTTP %d", code)
}

type robotRule struct {
	allow bool
	re    *regexp.Regexp
	n     int
}

type Robots struct {
	rules    []robotRule
	sitemaps []string
	delay    time.Duration
}

// parseRobots merges the groups naming us, or else the * groups.
func parseRobots(txt, agent string) *Robots {
	groups := map[string]*Robots{}
	var cur []string
	inRules := false
	var maps []string // these belong to no group
	sc := bufio.NewScanner(strings.NewReader(txt))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		if k == "user-agent" {
			if inRules {
				cur, inRules = nil, false
			}
			name := strings.ToLower(v)
			cur = append(cur, name)
			if groups[name] == nil {
				groups[name] = &Robots{}
			}
			continue
		}
		if k == "sitemap" {
			maps = append(maps, v)
			continue
		}
		if k != "allow" && k != "disallow" && k != "crawl-delay" {
			continue
		}
		inRules = true
		for _, name := range cur {
			g := groups[name]
			if k == "crawl-delay" {
				if s, err := strconv.ParseFloat(v, 64); err == nil && s >= 0 {
					g.delay = time.Duration(min(s, 120) * float64(time.Second))
				}
			} else if v != "" {
				p := strings.ReplaceAll(regexp.QuoteMeta(strings.TrimSuffix(v, "$")), `\*`, ".*")
				if strings.HasSuffix(v, "$") {
					p += "$"
				}
				if re, err := regexp.Compile("^" + p); err == nil {
					g.rules = append(g.rules, robotRule{k == "allow", re, len(v)})
				}
			}
		}
	}
	g := cmp.Or(groups[agent], groups["*"], &Robots{})
	g.sitemaps = maps
	return g
}

// allowed applies the longest matching rule; ties go to allow.
func (r *Robots) allowed(path string) bool {
	ok, best := true, -1
	for _, x := range r.rules {
		if x.re.MatchString(path) && (x.n > best || x.n == best && x.allow) {
			ok, best = x.allow, x.n
		}
	}
	return ok
}
