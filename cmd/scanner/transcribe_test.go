package main

import "testing"

func TestWordFixes(t *testing.T) {
	a := "Mostly sunny. Eyes in the mid-60s. East winds surround five miles an hour."
	b := "Mostly sunny. Highs in the mid-60s. East winds around five miles an hour."
	fx := wordFixes(a, b, "NWR wording")
	if len(fx) != 2 || fx[0].From != "Eyes" || fx[0].To != "Highs" || fx[1].From != "surround" || fx[1].To != "around" {
		t.Errorf("wordFixes = %+v", fx)
	}
}
