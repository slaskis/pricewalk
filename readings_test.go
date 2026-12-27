package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestReadings writes down how every stored product is read, for compare.sh.
// It does nothing in a normal test run.
func TestReadings(t *testing.T) {
	out, data := os.Getenv("READINGS"), os.Getenv("READINGS_DATA")
	if out == "" {
		t.Skip("only for compare.sh")
	}
	cfgs, err := loadMarkets("config", "")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(f)
	for _, c := range cfgs {
		ps, err := readLines[*Product](filepath.Join(data, c.Market, "products.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			state := "followed"
			if p.Retired != "" {
				state = "dropped"
			}
			line := func(what string, v any) {
				fmt.Fprintf(w, "%s\t%s\t%q %s\t%s: %v\n", state, c.Market, p.Name, p.ID(), what, v)
			}
			line("category", c.classify(p.Name, ""))
			line("excluded", c.exclude != nil && c.exclude.MatchString(fold(p.Name)))
			line("traits", c.traitsOf(p.Name))
			line("skipped page", boringRe.MatchString(p.Path) || shelfRe.MatchString(p.Path) || foreign(p.Country, p.Path))
			for _, v := range p.Variants {
				n, unit := packSize(p.Name, v.Label, c.Contents)
				line(fmt.Sprintf("size of %q", v.Label), fmt.Sprint(n, unit))
				line(fmt.Sprintf("condition of %q", v.Label), condition(v.Label, p.Name, p.Path, ""))
			}
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
