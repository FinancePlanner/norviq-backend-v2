package portfolio

import "testing"

func TestHoldingCurrency(t *testing.T) {
	s := func(v string) *string { return &v }
	cases := []struct {
		name     string
		stock    *string
		quote    string
		base     string
		want     string
		mismatch bool
	}{
		{"stock and quote agree", s("DKK"), "DKK", "USD", "DKK", false},
		{"stock differs from quote", s("USD"), "DKK", "USD", "USD", true},
		{"quote only", nil, "CAD", "USD", "CAD", false},
		{"nothing known", nil, "", "EUR", "EUR", false},
		{"invalid quote is unset", nil, "N/A", "EUR", "EUR", false},
		{"invalid stock currency is unset", s(""), "CAD", "USD", "CAD", false},
		{"invalid stock currency N/A", s("N/A"), "", "USD", "USD", false},
		{"invalid quote does not mismatch", s("USD"), "N/A", "EUR", "USD", false},
		{"pence quote matches pound stock", s("GBP"), "GBp", "USD", "GBP", false},
		{"lowercase normalised", s("dkk"), "DKK", "USD", "DKK", false},
	}
	for _, c := range cases {
		got, mm := HoldingCurrency(c.stock, c.quote, c.base)
		if got != c.want || mm != c.mismatch {
			t.Errorf("%s: got %q,%v want %q,%v", c.name, got, mm, c.want, c.mismatch)
		}
	}
}

func TestFirstFit(t *testing.T) {
	s := func(v string) *string { return &v }
	cases := []struct {
		name    string
		rows    []*string
		carried *string
		want    int
	}{
		{"no rows", nil, s("DKK"), -1},
		{"nil row, nil carried", []*string{nil}, nil, 0},
		{"nil row, code carried", []*string{nil}, s("DKK"), 0},
		{"code row, nil carried", []*string{s("DKK")}, nil, 0},
		{"equal codes", []*string{s("DKK")}, s("DKK"), 0},
		{"different codes", []*string{s("DKK")}, s("SEK"), -1},
		{"pounds and pence differ", []*string{s("GBP")}, s("GBp"), -1},
		{"pence and pounds differ", []*string{s("GBp")}, s("GBP"), -1},
		{"two spellings of pence fit", []*string{s("GBP"), s("GBp")}, s("GBX"), 1},
		{"first fit in order, past a misfit", []*string{s("DKK"), s("SEK"), s("SEK")}, s("SEK"), 1},
		{"an unset row before an exact match wins", []*string{s("DKK"), nil, s("SEK")}, s("SEK"), 1},
		{"nil carried takes the first row", []*string{s("DKK"), s("SEK")}, nil, 0},
		{"none of two fits", []*string{s("DKK"), s("SEK")}, s("EUR"), -1},
	}
	for _, c := range cases {
		if got := FirstFit(c.rows, c.carried); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}
