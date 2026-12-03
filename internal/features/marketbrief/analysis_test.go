package marketbrief

import "testing"

func TestBannedTerms(t *testing.T) {
	banned := []string{
		"price target", "The price target is high.", "Conviction is rising.", "convicção alta", "preço-alvo de 10",
		"My read is cautious.", "Na minha opinião, sobe.", "We recommend caution.", "Recomendamos cautela.",
		"Time to buy!", "Acredito que desce.", "Deve comprar já.", "PRICE TARGET", "Strong Buy rating",
	}
	for _, s := range banned {
		if !containsBannedTerm(s) {
			t.Errorf("%q should be banned", s)
		}
	}
	ok := []string{
		"The sell-off deepened.", "A buyback was announced.", "The inflation target is 2%.",
		"Vendas a retalho subiram.", "Objetivo de inflação.", "Overweighted by funds", "I thinking", "Convictions",
	}
	for _, s := range ok {
		if containsBannedTerm(s) {
			t.Errorf("%q should pass", s)
		}
	}
}

func TestAnalysisOK(t *testing.T) {
	g := []float64{6800.12, 0.42}
	if !analysisOK("The index closed at 6,800.12.", g) {
		t.Error("grounded text should pass")
	}
	if analysisOK("The index closed at 6,900.", g) {
		t.Error("ungrounded figure should fail")
	}
	if analysisOK("$NVDA led.", g) || analysisOK("Prices rose, $BRK.B too", g) {
		t.Error("ticker should fail")
	}
	if analysisOK("My view is calm.", g) {
		t.Error("banned term should fail")
	}
}
