package marketbrief

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"norviq-api/internal/features/earnings"
	"norviq-api/internal/platform/ai"
	"norviq-api/internal/platform/newsprovider"
	"norviq-api/internal/platform/yahoochart"
)

// Generator is MarketBriefGenerating.
type Generator interface {
	Generate(ctx context.Context, due Due) (GeneratedBrief, error)
}

// GeneratedBrief is GeneratedMarketBrief.
type GeneratedBrief struct {
	// Responses holds one brief per language, in languages order.
	Responses []Response
	Model     string
	// Edition is the language-neutral market data behind Responses; nil
	// from generators that predate it (test fakes).
	Edition *Edition

	// sources is what the kept items cite; it feeds Edition.Sources.
	sources []EditionSource
}

// Model labels (MarketBriefGenerator).
const (
	// DefaultModel: ":online" is OpenRouter's switch for web search;
	// another provider would reject the slug, and the fallback then takes
	// over.
	DefaultModel       = "anthropic/claude-haiku-4.5:online"
	fallbackModelLabel = "fallback-chain"
	// webSearchMaxUses caps Claude's billed searches per brief.
	webSearchMaxUses = 5
)

// EarningsCalendar is the slice of EarningsService the brief reads.
type EarningsCalendar interface {
	Fetch(ctx context.Context, q earnings.Query) ([]earnings.ItemResponse, error)
}

// LLMGenerator is MarketBriefGenerator: the numbers are fetched and
// formatted here, the model only writes text, in two calls. Call A writes
// the English brief. The web attempts come first, each standing alone so a
// draft that fails validation still gets the next: Claude with Anthropic's
// own web search while the Haiku trial is on, then a dedicated client on an
// OpenRouter `:online` model; if those fail, the app's ordinary chain writes
// it from the in-house facts alone and it is marked degraded. Call B
// translates the validated English into pt-PT with no search, down
// TranslateClients and then Fallback; if every rung fails, the run fails
// and no other writer is tried.
type LLMGenerator struct {
	Quotes yahoochart.QuoteProvider
	// Intraday is nil when series are not wanted; the edition then says so.
	Intraday yahoochart.IntradayProvider
	News     newsprovider.Provider // nil without a configured news chain
	Earnings EarningsCalendar
	// Movers is nil when the movers feature is off: no block, no missing key.
	Movers MoversSource
	// ClaudeWebClient is nil unless the Haiku trial and its web search are on.
	ClaudeWebClient ai.ChatClient
	ClaudeWebModel  string
	// WebClient is nil without an AI key or base URL.
	WebClient ai.ChatClient
	WebModel  string
	// Fallback is app.openAIChatClient, read lazily.
	Fallback func() ai.ChatClient
	// TranslateClients are the pt-PT translation rungs, tried in order;
	// Fallback is always tried last.
	TranslateClients []TranslateRung
	// Now is the clock: the edition's time, and every duration in its
	// provenance.
	Now    func() time.Time
	Logger *slog.Logger
}

// Generate implements Generator.
func (g *LLMGenerator) Generate(ctx context.Context, due Due) (GeneratedBrief, error) {
	at := g.Now()
	var symbols []string
	for _, in := range catalogInstruments(due.Slot) {
		symbols = append(symbols, in.Symbol)
	}
	fetched := g.Quotes.Quotes(ctx, symbols, at)
	logger := g.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	logger.Info("market_brief_quotes_fetched", "slot", due.Slot, "requested", len(symbols), "received", len(fetched))
	quotes, dropped := currentQuotes(fetched, due)
	sessions := sessionsFor(due.Slot, due.TradingDate)
	for _, market := range calendarExpiring(due.TradingDate) {
		logger.Warn("market_brief_calendar_expiring", "market", market, "date", due.TradingDate)
	}
	facts := buildFacts(due.Slot, due.TradingDate, quotes, g.headlines(ctx), g.calendar(ctx, due.TradingDate), sessions, at)
	movers, moversReason := g.fetchMovers(ctx, due, sessions)
	if movers != nil {
		facts.Movers = movers.facts()
	}
	series := g.series(ctx, due, at, quotes)
	attempts := []ProvenanceAttempt{}
	// try runs one write attempt and records it; on success it translates
	// the draft, records those attempts too, and builds the edition. A
	// translation failure is final: it wraps errTranslationExhausted.
	try := func(client ai.ChatClient, webSearch, strict bool, model string, degraded bool) (GeneratedBrief, error) {
		began := g.Now()
		w, err := g.write(ctx, client, webSearch, strict, model, due.Slot, facts)
		record := ProvenanceAttempt{Model: model, Outcome: AttemptOK, DurationMs: millisSince(began, g.Now())}
		if err != nil {
			record.Outcome, record.Error = AttemptFailed, attemptErrorClass(err)
		}
		attempts = append(attempts, record)
		if err != nil {
			return GeneratedBrief{}, err
		}
		tr, translateAttempts, err := translate(ctx, g.translateRungs(), w.draft, due.Slot, g.Now)
		attempts = append(attempts, translateAttempts...)
		if err != nil {
			if !errors.Is(err, errTranslationExhausted) {
				err = fmt.Errorf("%w: %w", errTranslationExhausted, err)
			}
			return GeneratedBrief{}, err
		}
		b := compose(due, quotes, tr, model, degraded, at)
		catalysts := catalystsFor(due.Slot, due.TradingDate, pickedEarnings(facts.Earnings, tr.En.Narrative.Items), at)
		prov := &EditionProvenance{
			Attempts:          attempts,
			DurationMs:        millisSince(at, g.Now()),
			UntranslatedItems: tr.Untranslated,
			OmittedAnalysis:   w.draft.OmittedAnalysis + tr.OmittedAnalysis,
		}
		if w.usage != nil {
			prov.WebSearches = w.usage.WebSearches
		}
		if w.draft.Ungrounded > 0 {
			prov.DroppedItems = map[string]int{LanguageEn: w.draft.Ungrounded}
		}
		b.sources = editionSources(b.Responses, w.index)
		e := buildEdition(due, quotes, dropped, series, sessions, b.Model, degraded, prov, catalysts, at)
		e.Sources = b.sources
		switch {
		case movers != nil:
			e.Movers = movers.edition()
			linkCatalysts(e.Movers, b.Responses[0].Narrative.Items, e.Sources)
		case moversReason != "":
			e.missing(MissingMovers, moversReason)
		}
		b.Edition = &e
		return b, nil
	}
	// final reports a failure no other writer can fix, logging it.
	final := func(err error) bool {
		if !errors.Is(err, errTranslationExhausted) {
			return false
		}
		logger.Warn("market_brief_translation_failed", "slot", due.Slot, "error", err.Error())
		return true
	}

	for _, web := range []struct {
		client ai.ChatClient
		model  string
		// strict: the rung reports its search results, so a citation must be
		// one of them. The OpenRouter rung reports none and is not checked.
		strict bool
	}{{g.ClaudeWebClient, g.ClaudeWebModel, true}, {g.WebClient, g.WebModel, false}} {
		if web.client == nil {
			continue
		}
		brief, err := try(web.client, true, web.strict, web.model, false)
		if err == nil {
			return brief, nil
		}
		if final(err) {
			return GeneratedBrief{}, err
		}
		logger.Warn("market_brief_web_attempt_failed", "slot", due.Slot, "model", web.model, "error", err.Error())
	}
	brief, err := try(g.Fallback(), false, true, fallbackModelLabel, true)
	if err != nil {
		final(err)
	}
	return brief, err
}

// pickedEarnings are the calendar rows of the companies the kept earnings
// items name, in the order first named, each once: the edition lists the
// reports the brief chose, not the first rows of the calendar. FACTS keeps
// the whole calendar.
func pickedEarnings(calendar []FactEarnings, items []NarrativeItem) []FactEarnings {
	bySymbol := map[string]FactEarnings{}
	for _, e := range calendar {
		if _, seen := bySymbol[e.Symbol]; !seen {
			bySymbol[e.Symbol] = e
		}
	}
	var out []FactEarnings
	picked := map[string]bool{}
	for _, it := range items {
		if it.Kind != KindEarnings {
			continue
		}
		for _, s := range it.Tickers {
			if e, ok := bySymbol[s]; ok && !picked[s] {
				picked[s] = true
				out = append(out, e)
			}
		}
	}
	return out
}

// translateRungs is TranslateClients with Fallback appended, built afresh
// per run so concurrent runs never share a backing array.
func (g *LLMGenerator) translateRungs() []TranslateRung {
	return append(slices.Clone(g.TranslateClients), TranslateRung{Client: g.Fallback(), Model: fallbackModelLabel})
}

// millisSince is end - start in whole milliseconds, never negative.
func millisSince(start, end time.Time) int64 {
	return max(end.Sub(start).Milliseconds(), 0)
}

// series fetches the intraday bars charted for the slot: the symbol's own
// session, up to now, ended on the scorecard's quote so the last point is
// the number the scorecard shows. A future's series ends at the quote's
// time. A cash index's ends at the earlier of the quote and the session
// close: US closes are stamped after 16:00 ET, and after the close the
// quote's price is the closing level. A symbol without a quote has no
// baseline to chart against; one whose bars stop more than maxSeriesGap
// short of that end (a holiday session, a stalled feed) is not charted.
// Each skipped symbol is logged with why.
func (g *LLMGenerator) series(ctx context.Context, due Due, at time.Time, quotes []yahoochart.Quote) map[string]*yahoochart.Intraday {
	out := map[string]*yahoochart.Intraday{}
	if g.Intraday == nil {
		return out
	}
	logger := g.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	drop := func(symbol, reason string, args ...any) {
		logger.Info("market_brief_series_dropped", append([]any{"symbol", symbol, "reason", reason}, args...)...)
	}
	bySymbol := map[string]yahoochart.Quote{}
	for _, q := range quotes {
		bySymbol[q.Symbol] = q
	}
	for _, symbol := range seriesSymbols(due.Slot) {
		q, ok := bySymbol[symbol]
		if !ok {
			drop(symbol, "no_quote")
			continue
		}
		start, hasWindow := seriesWindowStart(symbol, at)
		if !hasWindow {
			drop(symbol, "no_window")
			continue
		}
		d := g.Intraday.Intraday(ctx, symbol, yahoochart.IntradayInterval, start, at)
		var inWindow []yahoochart.Point
		if d != nil {
			for _, p := range d.Points {
				if !p.Time.Before(start) {
					inWindow = append(inWindow, p)
				}
			}
		}
		if len(inWindow) == 0 {
			drop(symbol, "no_bars")
			continue
		}
		anchor := q.MarketTime
		if end, ok := seriesSessionEnd(symbol, d.SessionEnd, inWindow[0].Time, at); ok && end.Before(anchor) {
			anchor = end
		}
		var kept []yahoochart.Point
		for _, p := range inWindow {
			if p.Time.Before(anchor) {
				kept = append(kept, p)
			}
		}
		if len(kept) == 0 {
			drop(symbol, "no_bars")
			continue
		}
		if gap := anchor.Sub(kept[len(kept)-1].Time); gap > maxSeriesGap {
			drop(symbol, "gap", "gap", gap)
			continue
		}
		kept = append(kept, yahoochart.Point{Time: anchor, Value: q.Price})
		cut := *d
		cut.Points = kept
		out[symbol] = &cut
	}
	return out
}

// currentQuotes is MarketBriefGenerator.currentQuotes: rows a reader sees
// must be from the trading day, and European rows from after the open (on
// Good Friday the DAX's last print is Thursday's close, inside the 18 h
// window). Context symbols keep the provider's 18 h rule.
func currentQuotes(quotes []yahoochart.Quote, due Due) (kept []yahoochart.Quote, dropped map[string]string) {
	rowSymbols, openSymbols := map[string]bool{}, map[string]bool{}
	for _, g := range catalogGroups(due.Slot) {
		for _, in := range g.instruments {
			rowSymbols[in.Symbol] = true
			if g.id == "eu_open" {
				openSymbols[in.Symbol] = true
			}
		}
	}
	kept, dropped = []yahoochart.Quote{}, map[string]string{}
	for _, q := range quotes {
		if rowSymbols[q.Symbol] {
			if LocalDate(q.MarketTime) != due.TradingDate {
				dropped[q.Symbol] = ReasonPreviousSession
				continue
			}
			if openSymbols[q.Symbol] && LocalMinutes(q.MarketTime) < europeanOpen {
				dropped[q.Symbol] = ReasonPreOpen
				continue
			}
		}
		kept = append(kept, q)
	}
	return kept, dropped
}

// written is Call A's validated English draft, with the source index its
// citations were checked against (nil: any https URL) and the reply's usage
// (nil when its client reports none).
type written struct {
	draft validatedDraft
	index *sourceIndex
	usage *ai.Usage
}

// write is Call A: one rung writes the English draft, which is parsed and
// validated.
func (g *LLMGenerator) write(ctx context.Context, client ai.ChatClient, webSearch, strict bool, model, slot string, facts Facts) (written, error) {
	messages, err := promptMessages(facts, webSearch)
	if err != nil {
		return written{}, err
	}
	reply, err := client.Chat(ctx, messages, nil, ai.ResponseFormatJSON)
	if err != nil {
		return written{}, err
	}
	// The rung decides how strict the check is, never the reply's shape.
	// The no-search fallback may cite only headlines; a strict rung is held
	// to the pages it reports (none reported fails closed); the unchecked
	// web rung keeps the any-https rule.
	var index *sourceIndex
	switch {
	case !webSearch:
		index = newSourceIndex(nil, facts.Headlines)
	case strict:
		if reply.Sources == nil {
			g.Logger.Warn("market_brief_sources_missing", "model", model)
		}
		index = newSourceIndex(reply.Sources, facts.Headlines)
	}
	d, err := parseEnDraft(reply.ContentString())
	if err != nil {
		return written{}, err
	}
	if len(d.Ignored) > 0 {
		g.Logger.Info("market_brief_draft_keys_ignored", "model", model, "keys", d.Ignored)
	}
	reporting := make([]string, 0, len(facts.Earnings))
	for _, e := range facts.Earnings {
		reporting = append(reporting, e.Symbol)
	}
	if facts.Movers != nil {
		for _, side := range [][]FactMover{facts.Movers.Gainers, facts.Movers.Losers} {
			for _, m := range side {
				reporting = append(reporting, m.Symbol)
			}
		}
	}
	grounded := facts.GroundedNumbers()
	itemGrounded := append(slices.Clone(grounded), facts.MoverNumbers()...)
	v, err := validateDraft(d, slot, grounded, itemGrounded, index, reporting)
	if err != nil {
		return written{}, err
	}
	if v.Dropped > 0 || v.Unlisted > 0 || v.OmittedAnalysis > 0 {
		g.Logger.Info("market_brief_items_dropped", "language", LanguageEn, "dropped", v.Dropped, "ungrounded", v.Ungrounded,
			"unlisted_source", v.Unlisted, "omitted_analysis", v.OmittedAnalysis)
	}
	return written{draft: v, index: index, usage: reply.Usage}, nil
}

// compose builds both languages' Responses from the translation: English
// from the draft trimmed to the surviving items, then pt-PT. Each carries
// its own Narrative.
func compose(due Due, quotes []yahoochart.Quote, tr translated, model string, degraded bool, at time.Time) GeneratedBrief {
	generatedAt := formatISOSeconds(at)
	response := func(language string, greeting *string, items []Item, narrative Narrative) Response {
		tradingDate, slot, ga := due.TradingDate, due.Slot, generatedAt
		return Response{
			Enabled:     true,
			TradingDate: &tradingDate,
			Slot:        &slot,
			Language:    language,
			Greeting:    greeting,
			Groups:      formatGroups(due.Slot, quotes, language),
			Items:       items,
			GeneratedAt: &ga,
			Degraded:    degraded,
			Narrative:   &narrative,
		}
	}
	return GeneratedBrief{Model: model, Responses: []Response{
		response(LanguageEn, tr.En.Greeting, tr.En.Items, tr.En.Narrative),
		response(LanguagePtPT, tr.Greeting, tr.Items, tr.Narrative),
	}}
}

func (g *LLMGenerator) headlines(ctx context.Context) []newsprovider.Item {
	if g.News == nil {
		return nil
	}
	items, err := g.News.FetchGeneral(ctx)
	if err != nil {
		g.Logger.Warn("market_brief_news_failed", "error", err.Error())
		return nil
	}
	return items
}

func (g *LLMGenerator) calendar(ctx context.Context, date string) []earnings.ItemResponse {
	if g.Earnings == nil {
		return nil
	}
	d := date
	items, err := g.Earnings.Fetch(ctx, earnings.Query{From: &d, To: &d})
	if err != nil {
		g.Logger.Warn("market_brief_earnings_failed", "error", err.Error())
		return nil
	}
	return items
}

// attemptErrorClass is why an attempt failed, as a class and never as the
// error's text.
func attemptErrorClass(err error) string {
	var tooFew *tooFewItemsError
	switch {
	case errors.Is(err, errUnparseableDraft):
		return "unparseable_draft"
	case errors.As(err, &tooFew):
		return "too_few_items"
	}
	return ai.ErrorClass(err)
}
