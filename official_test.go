package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

func TestOfficial(t *testing.T) {
	cfg, err := loadMarket("fishing-eu")
	if err != nil {
		t.Fatal(err)
	}
	web := &fakeWeb{mux: http.NewServeMux(), t: t}
	asked := map[string]int{}
	web.mux.HandleFunc("ec.europa.eu/", func(rw http.ResponseWriter, r *http.Request) {
		geo := r.URL.Query().Get("geo")
		asked[geo]++
		if geo == "NO" {
			rw.WriteHeader(500)
			return
		}
		// Two classes over three months; the second class has a gap.
		fmt.Fprintf(rw, `{"version":"2.0","class":"dataset","id":["freq","unit","coicop18","geo","time"],"size":[1,1,2,1,3],
			"value":{"0":1,"1":2,"2":3,"3":100,"5":97.5},"dimension":{
			"coicop18":{"category":{"index":{"CP01":0,"CP09221":1},"label":{"CP01":"Food","CP09221":"Sporting equipment (SD)"}}},
			"geo":{"category":{"index":{"%s":0}}},"time":{"category":{"index":{"2025-11":0,"2025-12":1,"2026-01":2}}}}}`, geo)
	})
	f, dir := newFetcher("test", 0, web), t.TempDir()
	ask := func(today string) Official {
		t.Helper()
		if err := updateOfficial(context.Background(), f, dir, today, []*Config{cfg}); err != nil {
			t.Fatal(err)
		}
		var o Official
		if err := readJSON(dir+"/official.json", &o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	o := ask("2026-12-01")
	got := o.beside(cfg)
	wantN := 0
	for c := range cfg.Countries {
		if countries[c].HICP && c != "NO" {
			wantN++
		}
	}
	if len(got) != wantN || got[0].Country != "AT" || got[0].Label != "Sporting equipment" || fmt.Sprint(got[0].Points) != "[{2025-11 100} {2026-01 97.5}]" {
		t.Errorf("%+v (want %d)", got, wantN)
	}
	if o.Values["DE"]["CP01"] != nil {
		t.Error("kept a class we don't follow")
	}
	if ask("2026-12-05"); asked["DE"] != 1 || asked["GB"] != 0 {
		t.Errorf("asked %v", asked)
	}
	if ask("2026-12-08"); asked["DE"] != 2 {
		t.Errorf("a week later: %v", asked)
	}
	delete(o.Values, "SE")
	if err := writeJSON(dir+"/official.json", o); err != nil {
		t.Fatal(err)
	}
	if ask("2026-12-05"); asked["DE"] != 2 || asked["SE"] != 3 {
		t.Errorf("only a country without values should not wait a week: %v", asked)
	}
	american, err := loadMarket("fishing-na")
	if err != nil {
		t.Fatal(err)
	}
	if err := updateOfficial(context.Background(), f, t.TempDir(), "2026-12-09", []*Config{american}); err != nil {
		t.Errorf("a market outside Eurostat: %v", err)
	}
	if err := o.readOfficial("DE", []byte(`{"id":["geo"],"size":[2],"value":{}}`), nil); err == nil {
		t.Error("two countries in one answer should not pass")
	}
}
