package main

import "strings"

// Country holds what we need to crawl, tax and talk about shops in one country.
// VAT holds consumer VAT rates by kind of goods (empty kind is the standard rate;
// nil means shops show prices before tax). When a rate changes, add a step and
// leave the old one, so that past prices keep theirs.
//
// VAT sources: Your Europe (EU rates), gesetze-im-internet.de UStG Anlage 2
// (coffee 12, prepared feed 37), RIS UStG 1994 § 10 / Anlage 1 & 2 (Austria:
// coffee not reduced so 20%, pet food 13%), CGI art. 278-0 bis / BOFiP
// BOI-TVA-LIQ-30-10-10 & -20 (France: retail coffee 5.5%, pet food 20%),
// Revenue.ie VATCA 2010 (Ireland: non-drinkable retail coffee 0%, pet food
// standard 23%), Belastingdienst, Skatteetaten, Skatteverket, and HMRC
// VFOOD7720 and notice 701/15.
type Country struct {
	Name     string               // as used in discovery prompts, e.g. "the United States"
	Currency string               // ISO 4217
	Language string               // Accept-Language header
	Locales  string               // space-padded URL locale prefixes belonging to this country
	Dotted   bool                 // shops often write thousands with dots, e.g. 1.299
	HICP     bool                 // Eurostat publishes its official price index; it stopped for the UK in 2020
	VAT      map[string][]vatStep // kind -> steps; nil for prices shown before tax
}

var countries = map[string]Country{
	"US": {
		Name: "the United States", Currency: "USD",
		Language: "en-US,en;q=0.8", Locales: " us en ",
	},
	"CA": {
		Name: "Canada", Currency: "CAD",
		Language: "en-CA,en;q=0.8", Locales: " ca en ",
	},
	"GB": {
		Name: "the United Kingdom", Currency: "GBP",
		Language: "en-GB,en;q=0.8", Locales: " gb uk en ",
		VAT: map[string][]vatStep{"": {{"", 20}}, "food": {{"", 0}}}, // food here means what we follow: coffee
	},
	"AT": {
		Name: "Austria", Currency: "EUR", Dotted: true, HICP: true,
		Language: "de-AT,de;q=0.9,en;q=0.5", Locales: " at de ",
		VAT: map[string][]vatStep{"": {{"", 20}}, "petfood": {{"", 13}}}, // coffee (CN 0901) is at the standard 20% rate
	},
	"DE": {
		Name: "Germany", Currency: "EUR", Dotted: true, HICP: true,
		Language: "de-DE,de;q=0.9,en;q=0.5", Locales: " de ",
		VAT: map[string][]vatStep{"": {{"", 19}}, "food": {{"", 7}}, "petfood": {{"", 7}}},
	},
	"DK": {
		Name: "Denmark", Currency: "DKK", Dotted: true, HICP: true,
		Language: "da-DK,da;q=0.9,en;q=0.5", Locales: " dk da ",
		VAT: map[string][]vatStep{"": {{"", 25}}},
	},
	"FR": {
		Name: "France", Currency: "EUR", HICP: true,
		Language: "fr-FR,fr;q=0.9,en;q=0.5", Locales: " fr ",
		VAT: map[string][]vatStep{"": {{"", 20}}, "food": {{"", 5.5}}}, // retail coffee 5.5%; companion-animal pet food 20%
	},
	"IE": {
		Name: "Ireland", Currency: "EUR", HICP: true,
		Language: "en-IE,en;q=0.8", Locales: " ie en ",
		VAT: map[string][]vatStep{"": {{"", 23}}, "food": {{"", 0}}}, // retail non-drinkable coffee is 0%; pet food is standard 23%
	},
	"NL": {
		Name: "the Netherlands", Currency: "EUR", Dotted: true, HICP: true,
		Language: "nl-NL,nl;q=0.9,en;q=0.5", Locales: " nl ",
		VAT: map[string][]vatStep{"": {{"", 21}}, "food": {{"", 9}}},
	},
	"NO": {
		Name: "Norway", Currency: "NOK", Dotted: true, HICP: true,
		Language: "nb-NO,nb;q=0.9,no;q=0.8,en;q=0.5", Locales: " no nb nn ",
		VAT: map[string][]vatStep{"": {{"", 25}}, "food": {{"", 15}}},
	},
	"SE": {
		Name: "Sweden", Currency: "SEK", Dotted: true, HICP: true,
		Language: "sv-SE,sv;q=0.9,en;q=0.5", Locales: " se sv ",
		VAT: map[string][]vatStep{"": {{"", 25}}, "food": {{"", 12}, {"2026-04-01", 6}, {"2028-01-01", 12}}},
	},
}

func dottedCurrency(currency string) bool {
	cur := strings.ToUpper(currency)
	for _, c := range countries {
		if c.Currency == cur && c.Dotted {
			return true
		}
	}
	return false
}
