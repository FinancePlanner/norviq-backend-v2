package marketbrief

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// bannedTerms are the phrases an analysis field may never carry: advice,
// price targets, conviction levels and first person. English and European
// Portuguese share one list because the translated text is checked too.
// Lower case; "-" is literal.
var bannedTerms = []string{
	// English
	"price target", "target price", "conviction", "overweight", "underweight",
	"strong buy", "buy rating", "sell rating", "we recommend", "i recommend",
	"should buy", "should sell", "time to buy", "time to sell", "buy the dip",
	"my read", "my view", "in my view", "i think", "i believe",
	// European Portuguese
	"preço-alvo", "preço alvo", "convicção", "sobreponderar", "subponderar",
	"recomendamos", "recomendo", "deve comprar", "deve vender", "devem comprar",
	"devem vender", "comprar na queda", "na minha opinião", "eu acho", "acredito que",
}

// containsBannedTerm reports whether text holds a banned term as a whole
// word or phrase, ignoring case. Go's \b is ASCII-only and would fail next
// to "ç" or "ã", so the boundary is checked on runes: the characters around
// a match must not be letters or digits.
func containsBannedTerm(text string) bool {
	lower := strings.ToLower(text)
	for _, term := range bannedTerms {
		for from := 0; ; {
			i := strings.Index(lower[from:], term)
			if i < 0 {
				break
			}
			start, end := from+i, from+i+len(term)
			if boundaryBefore(lower, start) && boundaryAfter(lower, end) {
				return true
			}
			from = start + 1
		}
	}
	return false
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func boundaryBefore(s string, i int) bool {
	r, size := utf8.DecodeLastRuneInString(s[:i])
	return size == 0 || !isWordRune(r)
}

func boundaryAfter(s string, i int) bool {
	r, size := utf8.DecodeRuneInString(s[i:])
	return size == 0 || !isWordRune(r)
}

// tickerRef matches a $TICKER, as Item text writes them, ended by a
// non-letter or the end of the text.
var tickerRef = regexp.MustCompile(`\$[A-Z][A-Z.]{0,5}(?:[^A-Za-z]|$)`)

func hasTickerRef(text string) bool { return tickerRef.MatchString(text) }

// analysisOK reports whether an analysis string may be published: every
// number is grounded, no banned term, no $TICKER.
func analysisOK(text string, grounded []float64) bool {
	return !hasTickerRef(text) && analysisTextOK(text, grounded)
}

// analysisTextOK is analysisOK without the ticker rule, for the one field
// (whyItMatters) that may name tickers.
func analysisTextOK(text string, grounded []float64) bool {
	return !containsBannedTerm(text) && isGrounded(text, grounded)
}

// ownReadings are every value the figures in text could mean, so a
// whyItMatters may quote a figure its own item already states.
func ownReadings(text string) []float64 {
	var out []float64
	for _, t := range numberTokens(text) {
		out = append(out, t.readings...)
	}
	return out
}
