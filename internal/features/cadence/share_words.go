package cadence

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/features/marketbrief"
	"norviq-api/internal/features/marketbrief/export"
)

// The words of a shared reading, in English and European Portuguese. They are
// the ones the web and iOS Cadence tabs show, written here once so that every
// client shares the same text. They describe; they never advise.

// trendYears is how far back the trend lens ranks (valuationYears: the other).
const trendYears = 15

type shareWords struct {
	lang string
	pt   bool
}

func wordsFor(lang string) shareWords {
	return shareWords{lang: lang, pt: lang == marketbrief.LanguagePtPT}
}

func (w shareWords) pick(en, pt string) string {
	if w.pt {
		return pt
	}
	return en
}

// zone is the zone's name; empty for one that has nothing to share.
func (w shareWords) zone(z string) string {
	switch Zone(z) {
	case ZoneX4:
		return "4x"
	case ZoneX3:
		return "3x"
	case ZoneX2:
		return "2x"
	case ZoneSteady:
		return w.pick("Steady", "Estável")
	case ZoneExtended:
		return w.pick("Extended", "Esticado")
	case ZoneVeryExtended:
		return w.pick("Very extended", "Muito esticado")
	default:
		return ""
	}
}

func (w shareWords) ladder() []export.CadenceStep {
	zones := []Zone{ZoneX4, ZoneX3, ZoneX2, ZoneSteady, ZoneExtended, ZoneVeryExtended}
	out := make([]export.CadenceStep, len(zones))
	for i, z := range zones {
		out[i] = export.CadenceStep{Zone: string(z), Label: w.zone(string(z))}
	}
	return out
}

// why says what the zone means and where the stock ranks. A zone a guard held
// says so instead, without the reason when that is the user's own bull case.
func (w shareWords) why(z *ZoneDTO) string {
	var parts []string
	if z.CappedZone != z.Zone {
		parts = append(parts, w.guard(z.GuardReason))
	} else if z.Percentile != nil {
		parts = append(parts, w.explanation(z)+".")
	}
	if c := w.comparison(z); c != "" {
		parts = append(parts, c+".")
	}
	return strings.Join(parts, " ")
}

func (w shareWords) guard(reason *string) string {
	if reason != nil && *reason == GuardFundamentalsWeakening {
		return w.pick("Held at Steady: revenue and free cash flow are both falling.",
			"Mantido em Estável: as receitas e o fluxo de caixa livre estão ambos a descer.")
	}
	return w.pick("Held at Steady by a safety check.", "Mantido em Estável por uma verificação de segurança.")
}

func (w shareWords) explanation(z *ZoneDTO) string {
	lens := w.pick("against its own price trend", "face à sua própria tendência do preço")
	if z.Basis == string(LensValuation) {
		lens = w.pick("against its own past valuation", "face à sua própria avaliação passada")
	}
	switch Zone(z.CappedZone) {
	case ZoneX4:
		return w.pick("Very low ", "Muito baixo ") + lens
	case ZoneX3:
		return w.pick("Low ", "Baixo ") + lens
	case ZoneX2:
		return w.pick("A little low ", "Um pouco baixo ") + lens
	case ZoneExtended:
		return w.pick("High ", "Alto ") + lens
	case ZoneVeryExtended:
		return w.pick("Very high ", "Muito alto ") + lens
	default:
		return w.pick("In its usual range", "No seu intervalo habitual")
	}
}

// comparison ranks the reading: "Lower than 94% of the last 15 years against
// its price trend".
func (w shareWords) comparison(z *ZoneDTO) string {
	if z.Percentile == nil {
		return ""
	}
	p := *z.Percentile
	lens, limit := w.pick("against its price trend", "face à tendência do preço"), trendYears
	if z.Basis == string(LensValuation) {
		lens, limit = w.pick("on valuation", "pela avaliação"), valuationYears
	}
	var window string
	if z.ShortHistory {
		months := z.HistoryMonths
		if months == 0 {
			months = z.SampleCount
		}
		years := w.decimal(strconv.FormatFloat(float64(months)/12, 'f', 1, 64))
		window = w.pick("its "+years+" years of history", "dos seus "+years+" anos de histórico")
	} else {
		n := max(1, min(limit, int(math.Round(float64(z.SampleCount)/12))))
		window = w.pick(fmt.Sprintf("the last %d years", n), fmt.Sprintf("dos últimos %d anos", n))
		if n == 1 {
			window = w.pick("the last year", "do último ano")
		}
	}
	switch {
	case p == 0:
		return w.pick("Lowest of ", "O mais baixo ") + window + " " + lens
	case p == 1:
		return w.pick("Highest of ", "O mais alto ") + window + " " + lens
	case p < 0.5:
		return fmt.Sprintf(w.pick("Lower than %d%% of ", "Abaixo de %d%% "), sharePercent(1-p)) + window + " " + lens
	default:
		return fmt.Sprintf(w.pick("Higher than %d%% of ", "Acima de %d%% "), sharePercent(p)) + window + " " + lens
	}
}

// sharePercent is a whole percent, 100 only when it is exactly all.
func sharePercent(share float64) int {
	if share >= 1 {
		return 100
	}
	return min(99, int(math.Round(share*100)))
}

var (
	monthsEn = [...]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
	monthsPt = [...]string{"jan", "fev", "mar", "abr", "mai", "jun", "jul", "ago", "set", "out", "nov", "dez"}
)

func (w shareWords) month(t time.Time) string {
	return w.pick(monthsEn[t.Month()-1], monthsPt[t.Month()-1])
}

// day is "29 Dec 2026". A date that does not parse is empty.
func (w shareWords) day(s string) string {
	t, err := time.Parse(dateLayout, s)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d %s %d", t.Day(), w.month(t), t.Year())
}

func (w shareWords) decimal(s string) string {
	if w.pt {
		return strings.Replace(s, ".", ",", 1)
	}
	return s
}

// nbsp keeps a figure and its currency on one line.
const nbsp = "\u00a0"

var isoCurrency = regexp.MustCompile(`^[A-Z]{3}$`)

// currencySigns are the symbols the clients' formatters print, per language;
// any other currency prints its code.
var currencySigns = map[string][2]string{
	"USD": {"$", "US$"}, "EUR": {"€", "€"}, "GBP": {"£", "£"}, "JPY": {"¥", "JP¥"},
	"CAD": {"CA$", "CA$"}, "AUD": {"A$", "AU$"}, "HKD": {"HK$", "HK$"}, "CNY": {"CN¥", "CN¥"}, "BRL": {"R$", "R$"},
}

// price prints v as the money contract does (docs/design-system-fixtures).
// Without a known currency it is a plain number, never a guessed "$".
func (w shareWords) price(v float64, currency string) string {
	if currency == "GBp" { // pence: never shown as pounds
		currency = "GBX"
	}
	known := isoCurrency.MatchString(currency)
	digits := 2
	if known && (currency == "JPY" || currency == "KRW") {
		digits = 0
	}
	num := w.number(v, digits)
	if !known {
		return num
	}
	sign, ok := currencySigns[currency]
	if w.pt {
		if !ok {
			sign[1] = currency
		}
		return num + nbsp + sign[1]
	}
	if !ok {
		return currency + nbsp + num
	}
	return sign[0] + num
}

// number groups thousands: "1,234.50"; in Portuguese "1234,50" and
// "12 345,60", where four digits stay together.
func (w shareWords) number(v float64, digits int) string {
	whole, frac, _ := strings.Cut(strconv.FormatFloat(v, 'f', digits, 64), ".")
	sep, point := w.pick(",", nbsp), w.pick(".", ",")
	if len(whole) > 3 && (!w.pt || len(whole) > 4) {
		var b strings.Builder
		for i, r := range whole {
			if i > 0 && (len(whole)-i)%3 == 0 {
				b.WriteString(sep)
			}
			b.WriteRune(r)
		}
		whole = b.String()
	}
	if frac == "" {
		return whole
	}
	return whole + point + frac
}

// percent is a share of a whole with one decimal, dropped when it is zero.
func (w shareWords) percent(share float64) string {
	if share > 0 && share < 0.001 {
		return w.decimal("<0.1%")
	}
	return w.decimal(strings.TrimSuffix(strconv.FormatFloat(share*100, 'f', 1, 64), ".0") + "%")
}
