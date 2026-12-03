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

// Banned terms survive hyphens, dashes, odd spaces, NFD accents and case,
// and the first-person and conviction phrases of both languages are caught.
func TestBannedTermsNormalised(t *testing.T) {
	banned := []string{
		"The price-target moved.", "The price  target moved.", "The price\u00a0target moved.", "price\u202ftarget",
		"price\u2013target", "price\u2014target", "price\u2011target", "price\ttarget", "preço\u00a0alvo",
		"Alta convicc\u0327a\u0303o.", "«Price target» raised", "We expect a rebound.", "In our view, rates peak.",
		"Acho que sobe.", "We think so.", "We believe it.", "We see upside.", "Our view is calm.",
		"High confidence in the move.", "Strong confidence.", "Analysts strongly believe it.",
		"Penso que sobe.", "Creio que desce.", "Na nossa opinião, sobe.", "A nosso ver, desce.",
		"Consideramos o risco.", "Esperamos que suba.", "NA  NOSSA\u00a0OPINIÃO",
	}
	for _, s := range banned {
		if !containsBannedTerm(s) {
			t.Errorf("%q should be banned", s)
		}
	}
	ok := []string{
		"The sell-off deepened.", "The sell\u2013off deepened.", "A buyback was announced.", "The inflation target is 2%.",
		"Vendas a retalho subiram.", "Objetivo de inflação.", "price targeté", "Convicçãoes", "Weekly views.",
		"Newsweek expects nothing.",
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
