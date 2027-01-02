package main

import "testing"

// A price read as 181548 instead of 181.548 must not count as a fall once we
// read it right, and a single misreading must not hide the real change.
func TestMisread(t *testing.T) {
	for _, c := range []struct {
		name   string
		prices []float64
		want   []bool // whether the step counts
		last   float64
	}{
		{"misread first", []float64{181548, 199.92, 199.92, 210}, []bool{false, true, false, true}, 210},
		{"misread once", []float64{213.12, 237759, 237.76}, []bool{false, true, true}, 237.76},
		{"clearance", []float64{69.99, 4.99, 4.99}, []bool{false, true, true}, 4.99},
	} {
		var tr tracker
		total := 0.0
		for i, p := range c.prices {
			r, ok := tr.step(Obs{Date: "2027-01-0" + string(rune('1'+i)), ID: "x", Price: p, Currency: "EUR"})
			if ok != c.want[i] {
				t.Errorf("%s: step %d counts: %v", c.name, i, ok)
			}
			total += r
		}
		if tr.last.Price != c.last {
			t.Errorf("%s: ended at %v", c.name, tr.last.Price)
		}
		if c.name == "misread first" && (total > .06 || total < .04) {
			t.Errorf("%s: moved by %v", c.name, total)
		}
	}
}
