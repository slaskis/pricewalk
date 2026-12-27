package main

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// bridge joins the regions of each topic, so that products can be compared
// between them, without tax. The regions keep their own data; the only thing
// stored here is which pages a model found equal across regions.
func bridge(apps []*App, data string) ([]*App, error) {
	byTopic := map[string][]*App{}
	for _, a := range apps {
		topic := a.cfg.Market[:strings.LastIndex(a.cfg.Market, "-")]
		byTopic[topic] = append(byTopic[topic], a)
	}
	var out []*App
	for _, topic := range slices.Sorted(maps.Keys(byTopic)) {
		parts := byTopic[topic]
		if len(parts) < 2 {
			continue
		}
		cfg := *parts[0].cfg
		cfg.Market = topic + "-world"
		cfg.regionOf = map[string]string{}
		cfg.Region = Region{Countries: map[string]string{}, Tax: worldTax(parts)}
		st := &Store{Dir: filepath.Join(data, cfg.Market), Matches: map[string][][2]string{}, FX: FX{Rates: map[string]float64{}}, last: map[string][2]Obs{}}
		if err := readJSON(st.Dir+"/matches.json", &st.Matches); err != nil {
			return nil, fmt.Errorf("%s: %w", cfg.Market, err)
		}
		var names []string
		seen := map[string]bool{}
		for _, a := range parts {
			names = append(names, a.cfg.Region.Name)
			for country, currency := range a.cfg.Countries {
				cfg.Countries[country], cfg.regionOf[country] = currency, a.cfg.Market
			}
			st.Shops = append(st.Shops, a.st.Shops...)
			for _, p := range a.st.Products {
				if !seen[p.ID()] {
					seen[p.ID()] = true
					st.Products = append(st.Products, p)
				}
			}
			maps.Copy(st.Matches, a.st.Matches)
			maps.Copy(st.last, a.st.last)
			maps.Copy(st.FX.Rates, a.st.FX.Rates)
			st.FX.Date = max(st.FX.Date, a.st.FX.Date)
		}
		cfg.Region.Name = joinList(names)
		out = append(out, &App{cfg: &cfg, st: st, f: parts[0].f, llm: parts[0].llm, today: parts[0].today, parts: parts})
	}
	return out, nil
}

func joinList(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	default:
		return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	}
}

func worldTax(parts []*App) string {
	var bits []string
	for _, a := range parts {
		if a.cfg.Tax == "" {
			continue
		}
		t := strings.Replace(a.cfg.Tax, "including VAT", "with VAT", 1)
		bits = append(bits, t+" in "+a.cfg.Region.Name)
	}
	if len(bits) == 0 {
		return ""
	}
	return "as each shop lists them: " + strings.Join(bits, ", ")
}

// saveMatches keeps what the regions don't know already.
func (a *App) saveMatches() error {
	own := maps.Clone(a.st.Matches)
	for _, p := range a.parts {
		for k := range p.st.Matches {
			delete(own, k)
		}
	}
	return writeJSON(a.st.Dir+"/matches.json", own)
}

func (a *App) publishWorld(dir string) error {
	var all []Obs
	for _, p := range a.parts {
		obs, err := p.st.observations()
		if err != nil {
			return err
		}
		all = append(all, p.st.withTax(p.cfg, obs, a.today)...)
	}
	slices.SortStableFunc(all, func(x, y Obs) int { return strings.Compare(x.Date, y.Date) })
	return writeSearch(dir, buildCompare(a.cfg, a.st, all, a.today), all)
}
