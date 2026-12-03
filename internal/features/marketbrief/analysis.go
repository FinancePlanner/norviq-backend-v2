package marketbrief

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// bannedTerms are the phrases an analysis field may never carry: advice,
// price targets, conviction levels and first person. English and European
// Portuguese share one list because the translated text is checked too.
// Written in lower case; they are matched in normalised form, so a hyphen
// in a term also matches a space, a dash or a non-breaking space.
var bannedTerms = []string{
	// English
	"price target", "target price", "conviction", "overweight", "underweight",
	"strong buy", "buy rating", "sell rating", "we recommend", "i recommend",
	"should buy", "should sell", "time to buy", "time to sell", "buy the dip",
	"my read", "my view", "in my view", "i think", "i believe",
	"we think", "we believe", "we expect", "we see", "our view", "in our view",
	"high confidence", "strong confidence", "strongly believe",
	// European Portuguese
	"preço-alvo", "preço alvo", "convicção", "sobreponderar", "subponderar",
	"recomendamos", "recomendo", "deve comprar", "deve vender", "devem comprar",
	"devem vender", "comprar na queda", "na minha opinião", "eu acho", "acredito que",
	"acho que", "penso que", "creio que", "na nossa opinião", "a nosso ver",
	"consideramos", "esperamos que",
}

// normalisedBannedTerms is bannedTerms through normaliseForTerms, once.
var normalisedBannedTerms = func() []string {
	out := make([]string, len(bannedTerms))
	for i, t := range bannedTerms {
		out[i] = normaliseForTerms(t)
	}
	return out
}()

// normaliseForTerms puts text in the form banned terms are matched in: NFC
// (an NFD "convicção" is the same word), lower case, every dash and hyphen
// and every Unicode space (NBSP, NNBSP, tab, newline) as one ASCII space.
func normaliseForTerms(text string) string {
	lower := strings.ToLower(norm.NFC.String(text))
	var b strings.Builder
	b.Grow(len(lower))
	space := false
	for _, r := range lower {
		if unicode.IsSpace(r) || unicode.Is(unicode.Pd, r) {
			if !space {
				b.WriteByte(' ')
			}
			space = true
			continue
		}
		space = false
		b.WriteRune(r)
	}
	return b.String()
}

// containsBannedTerm reports whether text holds a banned term as a whole
// word or phrase, after normaliseForTerms. Go's \b is ASCII-only and would
// fail next to "ç" or "ã", so the boundary is checked on runes: the
// characters around a match must not be letters or digits.
func containsBannedTerm(text string) bool {
	lower := normaliseForTerms(text)
	for _, term := range normalisedBannedTerms {
		if containsWord(lower, term) {
			return true
		}
	}
	return false
}

// containsWord reports whether s holds word with a word boundary on both
// sides.
func containsWord(s, word string) bool {
	if word == "" {
		return false
	}
	for from := 0; ; {
		i := strings.Index(s[from:], word)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(word)
		if boundaryBefore(s, start) && boundaryAfter(s, end) {
			return true
		}
		from = start + 1
	}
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

// macroAcronyms may collide with a company symbol and are never read as one:
// macro terms, currencies, and index and cross-asset names (an index-level
// regime or watch is what the brief wants).
var macroAcronyms = map[string]bool{
	"US": true, "UK": true, "EU": true, "CPI": true, "GDP": true, "PCE": true, "PMI": true,
	"ECB": true, "BOJ": true, "BOE": true, "FED": true, "FOMC": true, "ETF": true, "AI": true,
	"IPO": true, "EPS": true, "USD": true, "EUR": true, "JPY": true, "GBP": true, "CNY": true,
	"DAX": true, "VIX": true, "TNX": true, "FVX": true, "SPX": true, "NDX": true, "RUT": true,
	"DJI": true, "CAC": true, "FTSE": true, "STOXX": true, "NIKKEI": true, "HSI": true, "DXY": true,
	"WTI": true, "BTC": true, "ETH": true, "KOSPI": true, "TWII": true, "CSI": true, "NQ": true,
	"ES": true, "YM": true, "RTY": true, "GC": true, "CL": true, "HG": true,
}

// bareSymbol is a market symbol without its quote decorations: a leading
// "^", a trailing "=F", "=X" or "-USD".
func bareSymbol(s string) string {
	s = strings.TrimPrefix(s, "^")
	for _, suffix := range []string{"=F", "=X", "-USD"} {
		s = strings.TrimSuffix(s, suffix)
	}
	return s
}

// catalogSymbols are the brief's own instruments, as bare symbols and as
// their upper-cased display labels, derived from the catalog and the
// instrument metadata so a new instrument is covered without a list here.
var catalogSymbols = func() map[string]bool {
	out := map[string]bool{}
	for _, slot := range slots {
		for _, in := range catalogInstruments(slot) {
			out[bareSymbol(in.Symbol)] = true
			out[strings.ToUpper(in.Name)] = true
		}
	}
	for symbol := range instrumentMetas {
		out[bareSymbol(symbol)] = true
	}
	return out
}()

// isMarketSymbol reports whether s names a market instrument rather than a
// company: a macro, index or cross-asset name, or one of the catalog's.
func isMarketSymbol(s string) bool {
	bare := bareSymbol(s)
	return macroAcronyms[s] || macroAcronyms[bare] || catalogSymbols[bare]
}

// companySymbols are the symbols regime, read and watch may not name: the
// day's earnings calendar and every kept item's tickers, from two characters
// long, without market instruments (isMarketSymbol). The owner rule is no
// scenario on a single company; a company's name is left to the prompt.
func companySymbols(earnings []string, items []NarrativeItem) map[string]bool {
	out := map[string]bool{}
	add := func(s string) {
		if len(s) >= 2 && !isMarketSymbol(s) {
			out[s] = true
		}
	}
	for _, s := range earnings {
		add(s)
	}
	for _, it := range items {
		for _, s := range it.Tickers {
			add(s)
		}
	}
	return out
}

// namesSymbol reports whether text holds one of symbols as a whole word,
// case-sensitive: symbols are upper case, so "all" is not ALL.
func namesSymbol(text string, symbols map[string]bool) bool {
	for s := range symbols {
		if containsWord(text, s) {
			return true
		}
	}
	return false
}

// oneParagraph collapses every run of whitespace inside text, newlines
// included, to one ASCII space, so an analysis field is a single paragraph.
// A lone space that is not a line or tab character (an NBSP before "%", an
// NNBSP grouping pt-PT digits) is kept as written.
func oneParagraph(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	rs := []rune(text)
	for i := 0; i < len(rs); {
		if !unicode.IsSpace(rs[i]) {
			b.WriteRune(rs[i])
			i++
			continue
		}
		j := i
		for j < len(rs) && unicode.IsSpace(rs[j]) {
			j++
		}
		if j-i == 1 && !isBreakingSpace(rs[i]) {
			b.WriteRune(rs[i])
		} else {
			b.WriteByte(' ')
		}
		i = j
	}
	return b.String()
}

// isBreakingSpace is a tab or a line or paragraph break.
func isBreakingSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', '\u0085', '\u2028', '\u2029':
		return true
	}
	return false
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
