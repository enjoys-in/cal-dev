package ics

import "testing"

func TestSetProductName(t *testing.T) {
	defer func(old string) { ProdID = old }(ProdID)
	if ProdID != "-//Airsend//Calendar//EN" {
		t.Fatalf("default ProdID = %q", ProdID)
	}
	for in, want := range map[string]string{
		"":                "-//Airsend//Calendar//EN",
		" Acme Calendar ": "-//Acme Calendar//Calendar//EN",
		"Bad\r\nPRODID:x": "-//BadPRODID:x//Calendar//EN",
		"Two//Slashes":    "-//Two/Slashes//Calendar//EN",
	} {
		SetProductName(in)
		if ProdID != want {
			t.Errorf("SetProductName(%q): ProdID = %q, want %q", in, ProdID, want)
		}
	}
}
