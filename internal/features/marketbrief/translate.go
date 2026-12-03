package marketbrief

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/platform/ai"
)

// errTranslationExhausted is a translation no rung could produce.
var errTranslationExhausted = errors.New("translationExhausted")

// StageTranslate marks the provenance attempts of the translation pass.
const StageTranslate = "translate"

// TranslateRung is one model that may translate, tried in order.
type TranslateRung struct {
	Client ai.ChatClient
	Model  string
}

// translated is the pt-PT brief, plus the English draft cut down to the
// same surviving items and fields, so both languages stay in step.
type translated struct {
	Greeting  *string
	Narrative Narrative
	Items     []Item
	// Untranslated counts items dropped in both languages because their
	// pt-PT headline or summary was over its limit or its numbers differed.
	Untranslated int
	// OmittedAnalysis counts analysis fields omitted in both languages
	// for the same reasons, or for a banned term, $TICKER or company
	// symbol in pt-PT.
	OmittedAnalysis int
	// En is the English draft trimmed to match. Its own counters are those
	// of the write pass and are not changed.
	En validatedDraft
}

// ptLimit is the pt-PT limit for an English one: x1.25, rounded down.
func ptLimit(en int) int { return en * 5 / 4 }

// field is one string of the translation request.
type field struct{ id, text string }

// translationFields lists every string of en, in a stable order.
func translationFields(en validatedDraft) []field {
	var out []field
	add := func(id string, s *string) {
		if s != nil {
			out = append(out, field{id, *s})
		}
	}
	add("greeting", en.Greeting)
	add("regime", en.Narrative.Regime)
	add("read", en.Narrative.Read)
	for i := range en.Narrative.Watch {
		add("watch."+strconv.Itoa(i), &en.Narrative.Watch[i])
	}
	for i, it := range en.Narrative.Items {
		n := strconv.Itoa(i)
		add("item."+n+".headline", &it.Headline)
		add("item."+n+".summary", &it.Summary)
		add("item."+n+".why", it.WhyItMatters)
	}
	return out
}

// translateUserTurn is the prompt's STRINGS object, in field order.
func translateUserTurn(fields []field) (string, error) {
	var b bytes.Buffer
	b.WriteString("STRINGS:\n{")
	for i, f := range fields {
		if i > 0 {
			b.WriteString(",")
		}
		for _, s := range []string{f.id, f.text} {
			enc, err := marshalPlain(s)
			if err != nil {
				return "", err
			}
			b.Write(enc)
			if s == f.id {
				b.WriteString(":")
			}
		}
	}
	b.WriteString("}")
	return b.String(), nil
}

// marshalPlain is json.Marshal without HTML escaping, so "&" stays "&".
func marshalPlain(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// parseJSONObject reads a reply as an object of strings, taking the
// outermost {...} as parseEnDraft does, because models wrap JSON in fences or
// a sentence even under json_object.
func parseJSONObject(content string) (map[string]string, error) {
	raw, ok := outermostObject(content)
	if !ok {
		return nil, errUnparseableDraft
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return nil, errUnparseableDraft
	}
	return out, nil
}

// translate is Call B: it turns the validated English draft into pt-PT
// through a separate call with no search tool, trying each rung until one
// returns a usable reply. Every translated number must equal the English
// one. Items that fail are dropped in both languages and analysis fields
// that fail are omitted in both; see translated. now reads the clock for
// attempt durations.
func translate(ctx context.Context, rungs []TranslateRung, en validatedDraft, slot string, now func() time.Time) (translated, []ProvenanceAttempt, error) {
	fields := translationFields(en)
	user, err := translateUserTurn(fields)
	if err != nil {
		return translated{}, nil, err
	}
	var attempts []ProvenanceAttempt
	// lastTooFew is the latest rung's tooFewItemsError: a rung that kept too
	// few items is that rung's failure, and the next rung may keep more.
	var lastTooFew *tooFewItemsError
	for _, rung := range rungs {
		began := now()
		attempt := ProvenanceAttempt{Model: rung.Model, Stage: StageTranslate}
		finish := func(err error) {
			attempt.DurationMs = millisSince(began, now())
			if err != nil {
				attempt.Outcome, attempt.Error = AttemptFailed, attemptErrorClass(err)
			} else {
				attempt.Outcome = AttemptOK
			}
			attempts = append(attempts, attempt)
		}
		reply, err := askTranslation(ctx, rung, user, fields)
		if err != nil {
			finish(err)
			continue
		}
		out, err := applyTranslation(en, slot, reply)
		finish(err)
		if err != nil {
			var tooFew *tooFewItemsError
			if errors.As(err, &tooFew) {
				lastTooFew = tooFew
			}
			continue
		}
		return out, attempts, nil
	}
	// Exhausted. When some rung got as far as too few items, the error
	// stays that tooFewItemsError for errors.As; otherwise it counts rungs.
	if lastTooFew != nil {
		return translated{}, attempts, fmt.Errorf("%w: %w", errTranslationExhausted, lastTooFew)
	}
	return translated{}, attempts, fmt.Errorf("%w: %d rungs tried", errTranslationExhausted, len(attempts))
}

// askTranslation makes one rung's call and checks the reply carries every
// id with some text.
func askTranslation(ctx context.Context, rung TranslateRung, user string, fields []field) (map[string]string, error) {
	msg, err := rung.Client.Chat(ctx, []ai.Message{ai.Text("system", translatePrompt), ai.Text("user", user)}, nil, ai.ResponseFormatJSON)
	if err != nil {
		return nil, err
	}
	reply, err := parseJSONObject(msg.ContentString())
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(fields))
	for _, f := range fields {
		text := trimWhitespaceAndNewlines(reply[f.id])
		if text == "" {
			return nil, fmt.Errorf("%w: id %q missing or empty", errUnparseableDraft, f.id)
		}
		out[f.id] = text
	}
	return out, nil
}

// applyTranslation checks each translated string against its English one
// and builds the pt-PT brief and the trimmed English draft.
func applyTranslation(en validatedDraft, slot string, reply map[string]string) (translated, error) {
	var out translated
	enOut := en
	enOut.Narrative = Narrative{Items: []NarrativeItem{}}
	enOut.Items = []Item{}
	out.Narrative = Narrative{Items: []NarrativeItem{}}
	out.Items = []Item{}

	// analysis returns the pt-PT text of one analysis field, or false when
	// it must be omitted in both languages. ticker applies the $TICKER and
	// company-symbol rules (regime, read and watch).
	analysis := func(id, enText string, maxLen int, ticker bool) (string, bool) {
		pt := oneParagraph(reply[id])
		if swiftCount(pt) > ptLimit(maxLen) || !numbersMatch(enText, pt) || containsBannedTerm(pt) ||
			(ticker && (hasTickerRef(pt) || namesSymbol(pt, en.symbols))) {
			out.OmittedAnalysis++
			return "", false
		}
		return pt, true
	}
	optional := func(id string, enText *string, maxLen int, ticker bool) (enKept, ptKept *string) {
		if enText == nil {
			return nil, nil
		}
		pt, ok := analysis(id, *enText, maxLen, ticker)
		if !ok {
			return nil, nil
		}
		return enText, &pt
	}

	if en.Greeting != nil {
		pt := reply["greeting"]
		if swiftCount(pt) <= ptLimit(maxGreetingLength) && numbersMatch(*en.Greeting, pt) {
			enOut.Greeting, out.Greeting = en.Greeting, &pt
		} else {
			enOut.Greeting = nil
		}
	}
	enOut.Narrative.Regime, out.Narrative.Regime = optional("regime", en.Narrative.Regime, maxRegimeLength, true)
	enOut.Narrative.Read, out.Narrative.Read = optional("read", en.Narrative.Read, maxReadLength, true)
	for i, w := range en.Narrative.Watch {
		if pt, ok := analysis("watch."+strconv.Itoa(i), w, maxWatchLength, true); ok {
			enOut.Narrative.Watch = append(enOut.Narrative.Watch, w)
			out.Narrative.Watch = append(out.Narrative.Watch, pt)
		}
	}
	for i, it := range en.Narrative.Items {
		n := strconv.Itoa(i)
		headline, summary := reply["item."+n+".headline"], reply["item."+n+".summary"]
		if swiftCount(headline) > ptLimit(maxHeadlineLength) || !numbersMatch(it.Headline, headline) ||
			swiftCount(summary) > ptLimit(maxSummaryLength(slot)) || !numbersMatch(it.Summary, summary) {
			out.Untranslated++
			continue
		}
		enItem, ptItem := it, it
		ptItem.Headline, ptItem.Summary = headline, summary
		ptItem.Tickers = slices.Clone(it.Tickers)
		if it.WhyItMatters != nil {
			enItem.WhyItMatters, ptItem.WhyItMatters = optional("item."+n+".why", it.WhyItMatters, maxWhyLength, false)
		}
		enOut.Narrative.Items = append(enOut.Narrative.Items, enItem)
		enOut.Items = append(enOut.Items, en.Items[i])
		out.Narrative.Items = append(out.Narrative.Items, ptItem)
		out.Items = append(out.Items, Item{
			Kind: it.Kind, Text: legacyText(headline, summary),
			Tickers: slices.Clone(en.Items[i].Tickers), SourceURL: en.Items[i].SourceURL,
		})
	}
	if len(out.Items) < minItems {
		return translated{}, &tooFewItemsError{Language: LanguagePtPT, Kept: len(out.Items)}
	}
	out.En = enOut
	return out, nil
}

// numbersMatch is the parity check: the English text and its translation
// carry the same numbers, in any order.
func numbersMatch(en, pt string) bool {
	return slices.Equal(numberValues(en, LanguageEn), numberValues(pt, LanguagePtPT))
}

// numberValues is every number in text as a value, sorted and rounded to 6
// decimals. A number is a maximal run of digits with the separators of the
// language inside it. English groups with "," and has "." as the decimal
// mark. pt-PT groups with ".", or with a space, NBSP or NNBSP before exactly
// three digits, and has "," as the decimal mark. Bare small integers count,
// unlike numberTokens, so "Q3" and "T3" agree and "the 10-year" does not
// match a spelled-out "dez".
func numberValues(text, language string) []float64 {
	rs := []rune(text)
	isDigit := func(i int) bool { return i >= 0 && i < len(rs) && rs[i] >= '0' && rs[i] <= '9' }
	pt := language == LanguagePtPT
	var out []float64
	for i := 0; i < len(rs); {
		if !isDigit(i) {
			i++
			continue
		}
		var num strings.Builder
		decimal := false
		for {
			runStart := i
			for isDigit(i) {
				num.WriteRune(rs[i])
				i++
			}
			runLen := i - runStart
			if i >= len(rs) || decimal {
				break
			}
			c := rs[i]
			switch {
			case !pt && c == ',' && isDigit(i+1):
				i++
			case !pt && c == '.' && isDigit(i+1):
				num.WriteByte('.')
				decimal = true
				i++
			case pt && c == '.' && isDigit(i+1):
				i++
			case pt && c == ',' && isDigit(i+1):
				num.WriteByte('.')
				decimal = true
				i++
			case pt && isGroupSeparator(c) && runLen <= 3 && isDigit(i+1) && isDigit(i+2) && isDigit(i+3) && !isDigit(i+4):
				i++
			default:
				goto done
			}
		}
	done:
		if v, err := strconv.ParseFloat(num.String(), 64); err == nil {
			out = append(out, math.Round(v*1e6)/1e6)
		}
	}
	slices.Sort(out)
	return out
}
