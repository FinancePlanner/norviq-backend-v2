package marketbrief

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"norviq-api/internal/platform/ai"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// promptMessages is MarketBriefPrompt.messages: the fixed system prompt and
// a facts turn. One call writes both languages, so en and pt-PT carry the
// same facts in the same order. No assistant prefill, no sampling knobs:
// the chain's first rung is Haiku 5.5, which rejects both.
func promptMessages(f Facts, webSearch bool) ([]ai.Message, error) {
	factsJSON, err := swiftSortedJSON(f)
	if err != nil {
		return nil, err
	}
	research := "Web search is unavailable. Use only FACTS; sourceUrl is null or a headline url from FACTS. " +
		"Keep it short: at most 5 items per language, each under 300 characters."
	if webSearch {
		research = "Use web search for today's market news. Set sourceUrl to the exact URL of a search result you used, or a headline url from FACTS; never write any other URL."
	}
	return []ai.Message{
		ai.Text("system", systemPrompt),
		ai.Text("user", research+"\n\nSERVER-SELECTED FACTS:\n"+string(factsJSON)),
	}, nil
}

// draftItem is MarketBriefDraft.Item.
type draftItem struct {
	Kind      string
	Text      string
	Tickers   []string // nil when absent or null
	SourceURL *string
}

// draftSection is MarketBriefDraft.Section.
type draftSection struct {
	Greeting *string
	Items    []draftItem
}

// draft is MarketBriefDraft: the model's reply, before validation.
type draft struct {
	En   draftSection
	PtPT draftSection
}

func (d draft) section(language string) draftSection {
	if language == LanguageEn {
		return d.En
	}
	return d.PtPT
}

// outermostObject is the text from the first "{" to the last "}": models
// wrap JSON in fences or a sentence even under json_object.
func outermostObject(content string) ([]byte, bool) {
	start := strings.Index(content, "{")
	end := strings.LastIndex(content, "}")
	if start < 0 || end < 0 || start >= end {
		return nil, false
	}
	return []byte(content[start : end+1]), true
}

// parseDraft is MarketBriefDraft.parse: models wrap JSON in fences or a
// sentence even under json_object, so take the outermost object. Plain
// JSONDecoder semantics: exact keys, so "pt-PT" is read as written.
func parseDraft(content string) (draft, error) {
	raw, ok := outermostObject(content)
	if !ok {
		return draft{}, errUnparseableDraft
	}
	d, err := decodeDraft(raw)
	if err != nil {
		return draft{}, errUnparseableDraft
	}
	return d, nil
}

func decodeDraft(raw []byte) (draft, error) {
	fields, err := keyed(raw)
	if err != nil {
		return draft{}, err
	}
	var d draft
	for _, s := range []struct {
		key string
		dst *draftSection
	}{{"en", &d.En}, {"pt-PT", &d.PtPT}} {
		r, ok := fields[s.key]
		if !ok || isNull(r) {
			return d, errUndecodable
		}
		sec, err := decodeSection(r)
		if err != nil {
			return d, err
		}
		*s.dst = sec
	}
	return d, nil
}

func decodeSection(raw json.RawMessage) (draftSection, error) {
	fields, err := keyed(raw)
	if err != nil {
		return draftSection{}, err
	}
	var s draftSection
	if err := optionalValue(fields, "greeting", &s.Greeting); err != nil {
		return s, err
	}
	var items []json.RawMessage
	if err := requireValue(fields, "items", &items); err != nil {
		return s, err
	}
	for _, r := range items {
		f, err := keyed(r)
		if err != nil {
			return s, err
		}
		var it draftItem
		if err := requireValue(f, "kind", &it.Kind); err != nil {
			return s, err
		}
		if err := requireValue(f, "text", &it.Text); err != nil {
			return s, err
		}
		var tickers *[]string
		if err := optionalValue(f, "tickers", &tickers); err != nil {
			return s, err
		}
		if tickers != nil {
			it.Tickers = *tickers
		}
		if err := optionalValue(f, "sourceUrl", &it.SourceURL); err != nil {
			return s, err
		}
		s.Items = append(s.Items, it)
	}
	return s, nil
}

// Validator limits (MarketBriefValidator).
const (
	minItems          = 3
	maxGreetingLength = 120
)

type limits struct {
	maxItems, maxLength int
	kinds               map[string]bool
}

func limitsFor(slot string) limits {
	if slot == SlotMorning {
		return limits{10, 400, map[string]bool{KindHighlight: true, KindEarnings: true}}
	}
	return limits{8, 1000, map[string]bool{KindStory: true}}
}

// validatorOutput is MarketBriefValidator.Output.
type validatorOutput struct {
	Greeting *string
	Items    []Item
	// Dropped counts every rejected item; Ungrounded only those rejected
	// because a figure was not in the data the model was given.
	Dropped    int
	Ungrounded int
	// Unlisted counts sourceUrls the index rejected.
	Unlisted int
}

// swiftCount is String.count, approximated by runes (grapheme clusters in
// Swift; the two differ only for combining marks and emoji sequences).
func swiftCount(s string) int { return utf8.RuneCountInString(s) }

// validateSection is MarketBriefValidator.validate. A nil index means any
// https source counts; otherwise only a URL the index lists does, and it is
// rewritten to the listed page's own string.
func validateSection(sec draftSection, slot, language string, grounded []float64, index *sourceIndex) (validatorOutput, error) {
	lim := limitsFor(slot)
	kept := []Item{}
	dropped, ungrounded, unlisted := 0, 0, 0
	for _, it := range sec.Items {
		if len(kept) >= lim.maxItems {
			break
		}
		text := trimWhitespaceAndNewlines(it.Text)
		if !validKind(it.Kind) || !lim.kinds[it.Kind] || text == "" || swiftCount(text) > lim.maxLength {
			dropped++
			continue
		}
		source, wasUnlisted := resolveSource(it.SourceURL, index)
		if wasUnlisted {
			unlisted++
		}
		if source == nil && !isGrounded(text, grounded) {
			dropped++
			ungrounded++
			continue
		}
		raw := it.Tickers
		if raw == nil {
			raw = []string{}
		}
		kept = append(kept, Item{Kind: it.Kind, Text: text, Tickers: normalizeTickers(raw), SourceURL: source})
	}
	if len(kept) < minItems {
		return validatorOutput{}, &tooFewItemsError{Language: language, Kept: len(kept)}
	}
	var greeting *string
	if sec.Greeting != nil {
		g := trimWhitespaceAndNewlines(*sec.Greeting)
		if g != "" && swiftCount(g) <= maxGreetingLength {
			greeting = &g
		}
	}
	return validatorOutput{Greeting: greeting, Items: kept, Dropped: dropped, Ungrounded: ungrounded, Unlisted: unlisted}, nil
}

// resolveSource applies the source rule to one sourceUrl. Without web search
// the model saw no page but the headlines, so a link is only a source if the
// index lists it; it is then rewritten to the listed page's own string. A nil
// index means any https URL counts. unlisted reports a link the index
// rejected.
func resolveSource(raw *string, index *sourceIndex) (source *string, unlisted bool) {
	source = httpsURL(raw)
	if source == nil || index == nil {
		return source, false
	}
	listed, ok := index.lookup(*source)
	if !ok {
		return nil, true
	}
	u := listed.URL
	return &u, false
}

// isGrounded is MarketBriefValidator.isGrounded: every checked number
// matches some fact under one of its readings, allowing for the token's
// rounding tolerance or ±0.1% of a level.
func isGrounded(text string, grounded []float64) bool {
	for _, t := range numberTokens(text) {
		matched := false
		for _, r := range t.readings {
			for _, f := range grounded {
				if abs(f-r) <= max(t.tolerance, abs(f)*0.001) {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

var upper = cases.Upper(language.Und)

// normalizeTickers is MarketBriefValidator.tickers: trimmed, "$" removed,
// uppercased (Unicode full mapping, as String.uppercased()), matching
// [A-Z][A-Z.]{0,5}, de-duplicated.
func normalizeTickers(raw []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range raw {
		t := upper.String(strings.ReplaceAll(trimWhitespaces(v), "$", ""))
		if !isTicker(t) || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

func isTicker(t string) bool {
	if len(t) == 0 || len(t) > 6 || t[0] < 'A' || t[0] > 'Z' {
		return false
	}
	for i := 1; i < len(t); i++ {
		if (t[i] < 'A' || t[i] > 'Z') && t[i] != '.' {
			return false
		}
	}
	return true
}

// httpsURL is MarketBriefValidator.httpsURL: the trimmed string when it
// parses as a URL whose scheme is exactly "https" and has a host.
func httpsURL(raw *string) *string {
	if raw == nil {
		return nil
	}
	trimmed := trimWhitespaceAndNewlines(*raw)
	scheme, _, ok := strings.Cut(trimmed, ":")
	if !ok || scheme != "https" {
		return nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	return &trimmed
}

// enDraft is the English-only reply of Call A, before validation.
type enDraft struct {
	Greeting *string
	Regime   *string
	Read     *string
	Watch    []string
	Items    []enDraftItem
}

// enDraftItem is one themed item of an enDraft.
type enDraftItem struct {
	Kind         string
	Category     string
	Headline     string
	Summary      string
	WhyItMatters *string
	Tickers      []string // nil when absent or null
	SourceURL    *string
}

var enDraftKeys = map[string]bool{"greeting": true, "regime": true, "read": true, "watch": true, "items": true}

// parseEnDraft takes the outermost object of the reply, as parseDraft does.
// The top level is strict: an unknown key is an error.
func parseEnDraft(content string) (enDraft, error) {
	raw, ok := outermostObject(content)
	if !ok {
		return enDraft{}, errUnparseableDraft
	}
	d, err := decodeEnDraft(raw)
	if err != nil {
		return enDraft{}, errUnparseableDraft
	}
	return d, nil
}

func decodeEnDraft(raw []byte) (enDraft, error) {
	fields, err := keyed(raw)
	if err != nil {
		return enDraft{}, err
	}
	for k := range fields {
		if !enDraftKeys[k] {
			return enDraft{}, fmt.Errorf("%w: unknown key %q", errUndecodable, k)
		}
	}
	var d enDraft
	if err := optionalValue(fields, "greeting", &d.Greeting); err != nil {
		return d, err
	}
	if err := optionalValue(fields, "regime", &d.Regime); err != nil {
		return d, err
	}
	if err := optionalValue(fields, "read", &d.Read); err != nil {
		return d, err
	}
	var watch *[]string
	if err := optionalValue(fields, "watch", &watch); err != nil {
		return d, err
	}
	if watch != nil {
		d.Watch = *watch
	}
	var items []json.RawMessage
	if err := requireValue(fields, "items", &items); err != nil {
		return d, err
	}
	for _, r := range items {
		it, err := decodeEnDraftItem(r)
		if err != nil {
			return d, err
		}
		d.Items = append(d.Items, it)
	}
	return d, nil
}

func decodeEnDraftItem(raw json.RawMessage) (enDraftItem, error) {
	f, err := keyed(raw)
	if err != nil {
		return enDraftItem{}, err
	}
	var it enDraftItem
	if err := requireValue(f, "kind", &it.Kind); err != nil {
		return it, err
	}
	if err := requireValue(f, "headline", &it.Headline); err != nil {
		return it, err
	}
	if err := requireValue(f, "summary", &it.Summary); err != nil {
		return it, err
	}
	var category *string
	if err := optionalValue(f, "category", &category); err != nil {
		return it, err
	}
	if category != nil {
		it.Category = *category
	}
	if err := optionalValue(f, "whyItMatters", &it.WhyItMatters); err != nil {
		return it, err
	}
	var tickers *[]string
	if err := optionalValue(f, "tickers", &tickers); err != nil {
		return it, err
	}
	if tickers != nil {
		it.Tickers = *tickers
	}
	return it, optionalValue(f, "sourceUrl", &it.SourceURL)
}

// Category enum: the four themes of the brief. Anything else is no category.
var categories = map[string]bool{"equities": true, "rates_macro": true, "cross_asset": true, "policy": true}

// Field limits of the English draft, in characters. The pt-PT limits are
// these x1.25, rounded down.
const (
	maxHeadlineLength = 90
	maxWhyLength      = 220
	maxRegimeLength   = 160
	maxReadLength     = 700
	maxWatchEntries   = 3
	maxWatchLength    = 200
)

func maxSummaryLength(slot string) int {
	if slot == SlotMorning {
		return 300
	}
	return 800
}

// validatedDraft is validateDraft's output. Items[i] is the legacy item of
// Narrative.Items[i]; the lengths are always equal.
type validatedDraft struct {
	Greeting  *string
	Narrative Narrative
	Items     []Item
	// Dropped counts every rejected item; Ungrounded only those rejected
	// because a figure was not in the data the model was given.
	Dropped    int
	Ungrounded int
	// Unlisted counts sourceUrls the index rejected.
	Unlisted int
	// OmittedAnalysis counts analysis fields (regime, read, watch entries,
	// whyItMatters) left out for a figure not in FACTS, a banned term, a
	// $TICKER (outside whyItMatters) or a length over the limit.
	OmittedAnalysis int
}

// legacyText is the Item.Text old clients read: the headline, then the
// summary. whyItMatters is never folded in, so it keeps its analysis label.
func legacyText(headline, summary string) string {
	if strings.HasSuffix(headline, ".") || strings.HasSuffix(headline, "!") ||
		strings.HasSuffix(headline, "?") || strings.HasSuffix(headline, ":") {
		return headline + " " + summary
	}
	return headline + ". " + summary
}

// validateDraft checks the English draft. Items are dropped, never edited;
// an analysis field that fails is omitted and counted, and the brief still
// publishes.
func validateDraft(d enDraft, slot string, grounded []float64, index *sourceIndex) (validatedDraft, error) {
	lim := limitsFor(slot)
	out := validatedDraft{Narrative: Narrative{Items: []NarrativeItem{}}, Items: []Item{}}
	for _, it := range d.Items {
		if len(out.Items) >= lim.maxItems {
			break
		}
		headline, summary := trimWhitespaceAndNewlines(it.Headline), trimWhitespaceAndNewlines(it.Summary)
		if !validKind(it.Kind) || !lim.kinds[it.Kind] || headline == "" || summary == "" ||
			swiftCount(headline) > maxHeadlineLength || swiftCount(summary) > maxSummaryLength(slot) {
			out.Dropped++
			continue
		}
		source, unlisted := resolveSource(it.SourceURL, index)
		if unlisted {
			out.Unlisted++
		}
		text := legacyText(headline, summary)
		if source == nil && !isGrounded(text, grounded) {
			out.Dropped++
			out.Ungrounded++
			continue
		}
		raw := it.Tickers
		if raw == nil {
			raw = []string{}
		}
		tickers := normalizeTickers(raw)
		ni := NarrativeItem{Kind: it.Kind, Headline: headline, Summary: summary, Tickers: tickers, SourceURL: source}
		if categories[it.Category] {
			ni.Category = it.Category
		}
		if it.WhyItMatters != nil {
			own := append(ownReadings(headline+" "+summary), grounded...)
			ni.WhyItMatters = out.analysis(*it.WhyItMatters, maxWhyLength, func(s string) bool { return analysisTextOK(s, own) })
		}
		out.Narrative.Items = append(out.Narrative.Items, ni)
		out.Items = append(out.Items, Item{Kind: it.Kind, Text: text, Tickers: tickers, SourceURL: source})
	}
	if len(out.Items) < minItems {
		return validatedDraft{}, &tooFewItemsError{Language: LanguageEn, Kept: len(out.Items)}
	}
	if d.Greeting != nil {
		g := trimWhitespaceAndNewlines(*d.Greeting)
		if g != "" && swiftCount(g) <= maxGreetingLength {
			out.Greeting = &g
		}
	}
	groundedOK := func(s string) bool { return analysisOK(s, grounded) }
	if d.Regime != nil {
		out.Narrative.Regime = out.analysis(*d.Regime, maxRegimeLength, groundedOK)
	}
	if d.Read != nil {
		out.Narrative.Read = out.analysis(*d.Read, maxReadLength, groundedOK)
	}
	for _, w := range d.Watch {
		if len(out.Narrative.Watch) >= maxWatchEntries {
			break
		}
		if kept := out.analysis(w, maxWatchLength, groundedOK); kept != nil {
			out.Narrative.Watch = append(out.Narrative.Watch, *kept)
		}
	}
	return out, nil
}

// analysis trims an analysis field and returns it, or nil when it is empty
// (not counted) or too long or failing ok (counted in OmittedAnalysis).
func (v *validatedDraft) analysis(raw string, maxLen int, ok func(string) bool) *string {
	s := trimWhitespaceAndNewlines(raw)
	if s == "" {
		return nil
	}
	if swiftCount(s) > maxLen || !ok(s) {
		v.OmittedAnalysis++
		return nil
	}
	return &s
}
