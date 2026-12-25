package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	ccIndex = "https://index.commoncrawl.org"
	ccData  = "https://data.commoncrawl.org"
)

type capture struct {
	URL, Timestamp, Filename, Offset, Length string
}

// backfill walks Common Crawl's monthly snapshots, newest first, and reads old
// prices for products in the panel. It resumes where the last run stopped.
func (a *App) backfill(ctx context.Context, delay time.Duration) error {
	var crawls []struct{ ID string }
	todo := map[*Shop]map[string]*Product{}
	for _, s := range a.st.Shops {
		byPath := map[string]*Product{}
		for _, p := range a.st.Products {
			if p.Host == s.Host && p.Retired == "" {
				byPath[strings.TrimSuffix(p.Path, "/")] = p
			}
		}
		// Wait for a decent panel, since each snapshot is only read once.
		if n := len(byPath); n > 0 && (n >= a.cfg.PerShopCategory*len(a.cfg.Categories)/2 || daysSince(s.Added, a.today) >= 3) {
			todo[s] = byPath
		}
	}
	if len(todo) == 0 {
		return nil
	}
	b, err := a.cc(ctx, ccIndex+"/collinfo.json", nil, delay)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &crawls); err != nil {
		return err
	}
	failed := 0
	for i, c := range crawls {
		if i >= a.cfg.BackfillCrawls {
			break
		}
		for _, s := range a.st.Shops {
			key := c.ID + " " + s.Host
			if todo[s] == nil || a.st.Backfill[key] {
				continue
			}
			n, err := a.backfillShop(ctx, c.ID, s, todo[s], delay)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil { // often one big shop the index chokes on, so try the others
				log.Printf("history %s: %v", key, err)
				if failed++; failed >= 5 {
					return fmt.Errorf("common crawl keeps failing")
				}
				continue
			}
			failed = 0
			a.st.Backfill[key] = true
			log.Printf("history %s: %d of %d products had a price", key, n, len(todo[s]))
		}
	}
	return nil
}

func (a *App) backfillShop(ctx context.Context, crawl string, s *Shop, want map[string]*Product, delay time.Duration) (int, error) {
	q := url.Values{"url": {s.Host + commonPrefix(want) + "*"}, "output": {"json"},
		"filter": {"=status:200"}, "fl": {"url,timestamp,filename,offset,length"}}
	base := ccIndex + "/" + crawl + "-index?" + q.Encode()
	b, err := a.cc(ctx, base+"&showNumPages=true", nil, delay)
	if err != nil {
		return 0, err
	}
	var info struct{ Pages int }
	_ = json.Unmarshal(b, &info) // no captures: zero pages
	found := map[*Product]capture{}
	for pg := range min(info.Pages, 20) {
		b, err := a.cc(ctx, base+"&page="+strconv.Itoa(pg), nil, delay)
		if err != nil {
			return 0, err
		}
		for line := range bytes.Lines(b) {
			var c capture
			if json.Unmarshal(line, &c) != nil {
				continue
			}
			u, err := url.Parse(c.URL)
			if err != nil || u.RawQuery != "" {
				continue
			}
			if p := want[strings.TrimSuffix(cleanPath(u), "/")]; p != nil && len(c.Timestamp) >= 8 {
				found[p] = c
			}
		}
	}
	n := 0
	for p, c := range found {
		body, err := a.warc(ctx, c, delay/4)
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		if err != nil {
			log.Printf("history %s: %v", c.URL, err)
			continue
		}
		t := c.Timestamp
		if a.record(p, extract(body, p.Path, s.Rule), t[:4]+"-"+t[4:6]+"-"+t[6:8], "cc") > 0 {
			n++
		}
	}
	return n, nil
}

func commonPrefix(want map[string]*Product) string {
	pre := ""
	first := true
	for k := range want {
		if first {
			pre, first = k, false
		}
		for !strings.HasPrefix(k, pre) {
			pre = pre[:len(pre)-1]
		}
	}
	return pre[:strings.LastIndex(pre, "/")+1]
}

// cc calls Common Crawl one request at a time and backs off when told to.
func (a *App) cc(ctx context.Context, u string, hdr map[string]string, delay time.Duration) ([]byte, error) {
	pu, err := url.Parse(u)
	if err != nil {
		return nil, err
	}
	for try := 1; ; try++ {
		if err := a.f.wait(ctx, pu.Host, delay); err != nil {
			return nil, err
		}
		code, _, b, err := a.f.get(ctx, u, hdr, 64<<20)
		switch {
		case err == nil && (code == 200 || code == 206):
			return b, nil
		case err == nil && code == 404: // the index says 404 for "no captures"
			return nil, nil
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case try == 4:
			return nil, fmt.Errorf("common crawl: HTTP %d %v", code, err)
		}
		if err := a.f.wait(ctx, pu.Host, delay*time.Duration(10*try)); err != nil {
			return nil, err
		}
	}
}

func (a *App) warc(ctx context.Context, c capture, delay time.Duration) (string, error) {
	off, err1 := strconv.ParseInt(c.Offset, 10, 64)
	n, err2 := strconv.ParseInt(c.Length, 10, 64)
	if err1 != nil || err2 != nil || n <= 0 || n > 10<<20 {
		return "", fmt.Errorf("bad capture record")
	}
	b, err := a.cc(ctx, ccData+"/"+c.Filename, map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", off, off+n-1)}, delay)
	if err != nil {
		return "", err
	}
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	z.Multistream(false)
	raw, err := io.ReadAll(io.LimitReader(z, 12<<20))
	if err != nil {
		return "", err
	}
	// WARC headers, blank line, HTTP headers, blank line, body.
	parts := bytes.SplitN(raw, []byte("\r\n\r\n"), 3)
	if len(parts) < 3 {
		return "", fmt.Errorf("short WARC record")
	}
	return string(parts[2]), nil
}
