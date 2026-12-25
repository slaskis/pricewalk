package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	ccIndex = "https://index.commoncrawl.org"
	ccData  = "https://data.commoncrawl.org"
)

type capture struct {
	URL, Status, Timestamp, Filename, Offset, Length string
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
			n, copies, err := a.backfillShop(ctx, c.ID, s, todo[s], delay)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil { // skip this shop for today and try the others
				log.Printf("history %s: %v", key, err)
				if failed++; failed >= 5 {
					return fmt.Errorf("common crawl keeps failing")
				}
				continue
			}
			failed = 0
			a.st.Backfill[key] = true
			log.Printf("history %s: %d of %d products had a price (shop has %d copies there)", key, n, len(todo[s]), copies)
		}
	}
	return nil
}

func (a *App) backfillShop(ctx context.Context, crawl string, s *Shop, want map[string]*Product, delay time.Duration) (n, copies int, err error) {
	lines, err := a.captures(ctx, crawl, surt(s.Host, commonPrefix(want)), delay/4)
	if err != nil {
		return 0, 0, err
	}
	found := map[*Product]capture{}
	for _, line := range lines {
		_, js, ok := strings.Cut(line, " {")
		var c capture
		if !ok || json.Unmarshal([]byte("{"+js), &c) != nil || c.Status != "200" {
			continue
		}
		copies++
		u, err := url.Parse(c.URL)
		if err != nil || u.RawQuery != "" {
			continue
		}
		if p := want[strings.TrimSuffix(cleanPath(u), "/")]; p != nil {
			c.Timestamp = strings.Fields(line)[1]
			if len(c.Timestamp) >= 8 {
				found[p] = c
			}
		}
	}
	for p, c := range found {
		body, err := a.warc(ctx, c, delay/4)
		if ctx.Err() != nil {
			return n, copies, ctx.Err()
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
	return n, copies, nil
}

// surt is how Common Crawl sorts URLs: "com,example)/products/".
func surt(host, path string) string {
	parts := strings.Split(bareHost(host), ".")
	slices.Reverse(parts)
	return strings.Join(parts, ",") + ")" + strings.ToLower(path)
}

// captures returns a snapshot's index lines for URLs starting with prefix. It
// reads the sorted index files directly, because the lookup server in front of
// them is slow and often down. cluster.idx names the first URL of every block of
// 3,000, so a binary search finds the few blocks that matter.
func (a *App) captures(ctx context.Context, crawl, prefix string, delay time.Duration) ([]string, error) {
	base := ccData + "/cc-index/collections/" + crawl + "/indexes/"
	read := func(file string, from, to int64) ([]byte, error) {
		return a.cc(ctx, base+file, map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", from, to-1)}, delay)
	}
	size, err := a.f.size(ctx, base+"cluster.idx")
	if err != nil {
		return nil, err
	}
	key := func(line string) string { k, _, _ := strings.Cut(line, " "); return k }

	const probe, near = 16 << 10, 64 << 10
	lo, hi := int64(0), size // the last line sorting before prefix starts in [lo, hi)
	for hi-lo > near {
		mid := (lo + hi) / 2
		b, err := read("cluster.idx", mid, min(mid+probe, size))
		if err != nil {
			return nil, err
		}
		ls := strings.SplitN(string(b), "\n", 3)
		if len(ls) < 3 {
			return nil, fmt.Errorf("unreadable index at %d", mid)
		}
		if key(ls[1]) < prefix {
			lo = mid + int64(len(ls[0])) + 1
		} else {
			hi = mid + int64(len(ls[0])) + 1
		}
	}

	type block struct {
		file     string
		from, to int64
	}
	var blocks []block
	rest, before := "", ""
	add := func(line string) {
		f := strings.Split(line, "\t")
		if len(f) < 4 {
			return
		}
		off, _ := strconv.ParseInt(f[2], 10, 64)
		n, _ := strconv.ParseInt(f[3], 10, 64)
		if l := len(blocks); l > 0 && blocks[l-1].file == f[1] && blocks[l-1].to == off {
			blocks[l-1].to += n // neighbours are fetched in one go
			return
		}
		blocks = append(blocks, block{f[1], off, off + n})
	}
scan:
	for at := lo; at < size; at += near {
		b, err := read("cluster.idx", at, min(at+near, size))
		if err != nil {
			return nil, err
		}
		ls := strings.Split(rest+string(b), "\n")
		rest = ls[len(ls)-1]
		for _, line := range ls[:len(ls)-1] {
			switch k := key(line); {
			case k < prefix:
				before = line
			case strings.HasPrefix(k, prefix):
				if before != "" { // the block before may already hold our first URLs
					add(before)
					before = ""
				}
				add(line)
			default:
				break scan
			}
		}
	}
	if before != "" {
		add(before)
	}

	var out []string
	for _, x := range blocks {
		b, err := read(x.file, x.from, min(x.to, x.from+48<<20))
		if err != nil {
			return nil, err
		}
		z, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(z)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), prefix) {
				out = append(out, sc.Text())
			}
		}
	}
	return out, nil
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
