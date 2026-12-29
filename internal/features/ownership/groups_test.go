package ownership

import "testing"

func TestVanguardIsOneHolder(t *testing.T) {
	// 102909 filed for the whole firm up to Q4 2025; from Q1 2026 its parts,
	// 2100119 and 2100121 among them, file on their own.
	for _, cik := range []string{
		"102909", "2100119", "2100121", "933478", "1811242",
		"1680208", "1550100", "947529", "1767306",
	} {
		if key, name := GroupOf(cik); key != "vanguard" || name != "Vanguard" {
			t.Errorf("GroupOf(%s) = %q, %q, want vanguard, Vanguard", cik, key, name)
		}
	}
	// Vanguard Capital Wealth Advisors is an unrelated firm.
	if key, name := GroupOf("1730578"); key != "" || name != "" {
		t.Errorf("GroupOf(1730578) = %q, %q, want none", key, name)
	}
}

func TestJanusHendersonIsOneHolder(t *testing.T) {
	for _, cik := range []string{"1274173", "2146052"} {
		if key, name := GroupOf(cik); key != "janus-henderson" || name != "Janus Henderson" {
			t.Errorf("GroupOf(%s) = %q, %q", cik, key, name)
		}
	}
}
