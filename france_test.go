package main

import "testing"

func TestFrance(t *testing.T) {
	for _, c := range [][3]string{
		{"coffee-eu", "Malongo Café en grains Éthiopie 500g", "Beans and ground"},
		{"coffee-eu", "Lavazza Café moulu Espresso 250g", "Beans and ground"},
		{"coffee-eu", "L'OR Espresso 20 Dosettes", "Capsules"},
		{"coffee-eu", "Nescafé Café soluble 200g", "Instant"},
		{"pets-eu", "Royal Canin Croquettes Chien Adulte 12 kg", "Dog food"},
		{"pets-eu", "Purina Litière pour Chat 10 l", "Cat litter"},
		{"pets-eu", "Julius-K9 Harnais Chien", "Gear"},
		{"pets-eu", "K&H Lit surélevé pour chien", "Gear"},
		{"pets-eu", "Coussin de gel refroidisseur pour chien", "Gear"},
		{"pets-eu", "Tapis de fouille pour chien", "Gear"},
		{"pets-eu", "Orijen Regional Red pour chiens viandes et poissons", "Dog food"},
		{"appliances-eu", "Dyson Aspirateur balai V15", "Vacuum cleaners"},
		{"appliances-eu", "De'Longhi Cafetière Expresso", "Coffee and tea"},
		{"appliances-eu", "Seb Friteuse sans huile", "Food preparation"},
		{"appliances-eu", "Calor Centrale vapeur", "Irons and fans"},
		{"audio-eu", "Sony Casque Bluetooth WH-1000XM5", "Headphones"},
		{"audio-eu", "JBL Enceinte Bluetooth Flip 6", "Wireless speakers"},
		{"audio-eu", "Audio-Technica Platine vinyle AT-LP120X", "Turntables"},
		{"audio-eu", "Sonos Barre de son Beam", "Soundbars"},
		{"fishing-eu", "Shimano Moulinet Stradic 2500", "Reels"},
		{"fishing-eu", "Daiwa Canne à pêche Spinning", "Rods"},
		{"fishing-eu", "Rapala Leurre Poisson nageur", "Lures"},
		{"games-eu", "Manette DualSense PS5", "Accessories"},
		{"tools-eu", "Bosch Perceuse visseuse 18V", "Drills and drivers"},
		{"tools-eu", "Makita Scie circulaire 18V", "Saws"},
		{"tools-eu", "DeWalt Meuleuse d'angle", "Sanders and grinders"},
		{"coffee-eu", "The Espresso - Medium Roast 500g", "Beans and ground"},
		{"audio-eu", "Soundbar supports Dolby Atmos", "Soundbars"},
		{"tools-eu", "Bosch Perceuse visseuse 18V coffret", "Drills and drivers"},
		{"appliances-eu", "Ninja Foodi Air Fryer Oven with Rotisserie", "Food preparation"},
		{"appliances-eu", "Cuisinart Griddler Indoor BBQ Grill", "Food preparation"},
		{"games-eu", "Warhammer 40,000: Space Marine 2 - PS5", "PlayStation"},
		{"games-eu", "Backbone One Controller for iPhone", "Accessories"},
		{"games-eu", "Lenovo Legion Go 8AHP2 AMD Ryzen Z2 Handheld Gaming Console", "Consoles"},
		{"games-eu", "ASUS ROG Ally Ryzen Z1 Handheld Gaming Console", "Consoles"},
		{"toys-eu", "Asmodee Jeu de société Catan", "Board games"},
		{"toys-eu", "Jellycat Peluche Lapin", "Dolls and soft toys"},
	} {
		cfg, err := loadMarket(c[0])
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.classify(c[1], ""); got != c[2] {
			t.Errorf("%s %q: got %s want %s", c[0], c[1], got, c[2])
		}
		if cfg.exclude != nil && cfg.exclude.MatchString(fold(c[1])) {
			t.Errorf("%s %q: excluded", c[0], c[1])
		}
	}
	for _, c := range [][2]string{
		{"appliances-eu", "Severin elektrisch barbecue tafelgrill"},
		{"games-eu", "Total War: Warhammer III"},
	} {
		cfg, err := loadMarket(c[0])
		if err != nil {
			t.Fatal(err)
		}
		if cfg.exclude != nil && cfg.exclude.MatchString(fold(c[1])) {
			t.Errorf("%s %q: should not be excluded", c[0], c[1])
		}
	}
	for _, c := range [][2]string{
		{"coffee-eu", "Thé vert bio 100g"},
		{"audio-eu", "Support mural enceinte Sonos"},
		{"appliances-eu", "Bosch Opvaskemaskine"},
		{"appliances-eu", "Weber Propane Gas Grill"},
		{"appliances-eu", "Staub Cast Iron Dutch Oven"},
		{"games-eu", "NVIDIA GeForce RTX 5070 Grafikkarte"},
		{"games-eu", "AMD Ryzen 7 9800X3D Processor"},
		{"games-eu", "Warhammer AoS Starter Deck Box"},
	} {
		cfg, err := loadMarket(c[0])
		if err != nil {
			t.Fatal(err)
		}
		if cfg.exclude == nil || !cfg.exclude.MatchString(fold(c[1])) {
			t.Errorf("%s %q: expected excluded", c[0], c[1])
		}
	}
	for in, want := range map[string]bool{"FR /fr/x": false, "FR /fr-fr/x": false, "FR /fr-be/x": true, "FR /en/x": true,
		"AT /ee/et/x": true, "AT /at/de/x": false, "DE /de/en/x": true, "DE /de/de/x": false, "DE /si/sl/x": true, "CA /en/ca/x": false, "DE /tv/us/x": false, "DE /ar-us/x": true} {
		if got := foreign(in[:2], in[3:]); got != want {
			t.Errorf("%s: %v", in, got)
		}
	}
	for in, want := range map[string]string{"Reconditionné": "refurbished", "Déballé": "open box", "D'occasion": "used", "Special Occasion Blend": "", "Seconde main": "used", "Neuf": ""} {
		if got := condition(in, "X", "/x", ""); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
	if q, u := packSize("Café 36 dosettes", "", true); q != 36 || u != "pc" {
		t.Errorf("dosettes: %v %q", q, u)
	}
	if q, u := packSize("Tresse 150 mètres", "", false); q != 150 || u != "m" {
		t.Errorf("metres: %v %q", q, u)
	}
	for _, p := range []string{"/panier", "/mon-compte", "/cgv", "/carte-cadeau"} {
		if !boringRe.MatchString(p) {
			t.Errorf("expected boring: %s", p)
		}
	}
	if !shelfRe.MatchString("/marques/sony") {
		t.Error("expected /marques/ to be a shelf")
	}
}
