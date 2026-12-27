package main

import (
	"bytes"
	"cmp"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// searchSchema is the database the Compare page downloads. An item is a product
// across shops, a row of it is one variant, and an offer is that variant in one
// shop. Prices are in the shop's currency; eur is the same price in euros, so
// that offers can be filtered and sorted across currencies. net and neteur are
// without tax, tax is the VAT rate in percent, and calc is 1 where the shop shows
// its price without VAT and we added it.
const searchSchema = `pragma page_size=4096;
create table meta(topic, updated, fx_date, tax);
create table fx(cur primary key, rate) without rowid;
create table item(id integer primary key, name, brand, cat, shops int, gap real, netgap real, regions int);
create table offer(id integer primary key, item int, row int, label, shop, country, cur, cond,
  price real, eur real, qty real, unit, out int, was real, since, url, net real, tax real, neteur real, calc int);
create table price(offer int, day, price real, old int, primary key(offer, day)) without rowid;
create virtual table fts using fts5(name, brand, label, content='', tokenize='unicode61 remove_diacritics 2', prefix='2 3');
`

func quote(s string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(s, "\x00", ""), "'", "''") + "'"
}

func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func bit(b bool) int {
	if b {
		return 1
	}
	return 0
}

func orNull(f float64) string {
	if f == 0 {
		return "null"
	}
	return num(f)
}

func searchSQL(c Compare, obs []Obs) string {
	var b strings.Builder
	b.WriteString(searchSchema + "begin;\n")
	fmt.Fprintf(&b, "insert into meta values(%s,%s,%s,%s);\n", quote(c.Topic), quote(c.Updated), quote(c.FX.Date), quote(c.Tax))
	for _, s := range c.Shops {
		if r := c.FX.Rates[s.Currency]; r > 0 {
			fmt.Fprintf(&b, "insert or ignore into fx values(%s,%s);\n", quote(s.Currency), num(r))
		}
	}
	ids := map[string]int{}
	n := 0
	for i, it := range c.Items {
		gap, netGap := 0.0, 0.0
		for r, row := range it.Rows {
			var with, without []float64 // euros, one or more per shop in stock
			shops := map[int]bool{}
			for _, o := range row.Offers {
				s := c.Shops[o.Shop]
				if o.Net == 0 {
					o.Net = o.Price
				}
				eur, netEur := 0.0, 0.0
				if rate := c.FX.Rates[s.Currency]; rate > 0 {
					eur, netEur = o.Price/rate, o.Net/rate
				}
				if eur > 0 && !o.Out {
					with, without = append(with, eur), append(without, netEur)
					shops[o.Shop] = true
				}
				n++
				ids[o.vid] = n
				fmt.Fprintf(&b, "insert into offer values(%d,%d,%d,%s,%s,%s,%s,%s,%s,%s,%s,%s,%d,%s,%s,%s,%s,%s,%s,%d);\n", n, i+1, r,
					quote(row.Label), quote(s.Host), quote(s.Country), quote(s.Currency), quote(cmp.Or(row.Cond, "new")),
					num(o.Price), orNull(eur), orNull(o.Qty), quote(o.Unit), bit(o.Out), orNull(o.Was), quote(o.Since), quote("https://"+s.Host+o.Path),
					num(round(o.Net)), num(o.Tax), orNull(netEur), bit(o.Calc))
				fmt.Fprintf(&b, "insert into fts(rowid,name,brand,label) values(%d,%s,%s,%s);\n", n, quote(it.Name), quote(it.Brand), quote(row.Label))
			}
			if len(shops) > 1 {
				gap = max(gap, slices.Max(with)/slices.Min(with)-1)
				netGap = max(netGap, slices.Max(without)/slices.Min(without)-1)
			}
		}
		fmt.Fprintf(&b, "insert into item values(%d,%s,%s,%s,%d,%s,%s,%d);\n", i+1, quote(it.Name), quote(it.Brand), quote(it.Category), it.Shops, num(round(gap*100)), num(round(netGap*100)), it.Regions)
	}
	for _, o := range obs {
		if id := ids[o.ID]; id > 0 && !o.made {
			old := 0
			if o.Src != "" {
				old = 1
			}
			fmt.Fprintf(&b, "insert or ignore into price values(%d,%s,%s,%d);\n", id, quote(o.Date), num(o.Price), old)
		}
	}
	b.WriteString("create index offer_item on offer(item, row);\ninsert into fts(fts) values('optimize');\ncommit;\nanalyze;\nvacuum;\n")
	return b.String()
}

// writeSearch builds search.db with the sqlite3 command, which GitHub's machines
// have. That keeps this program free of dependencies.
func writeSearch(dir string, c Compare, obs []Obs) error {
	bin, err := exec.LookPath("sqlite3")
	if err != nil {
		log.Print("sqlite3 is not installed, so the Compare page gets no data")
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "search.db.tmp")
	os.Remove(tmp)
	cmd := exec.Command(bin, "-bail", tmp)
	cmd.Stdin = strings.NewReader(searchSQL(c, obs))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("building search.db: %v: %.500s", err, stderr.String())
	}
	return os.Rename(tmp, filepath.Join(dir, "search.db"))
}
