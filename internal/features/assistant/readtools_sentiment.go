package assistant

import (
	"context"
	"regexp"
	"strings"

	"norviq-api/internal/features/insights"
	"norviq-api/internal/platform/ai"
)

// The sentiment tools read Norviq's stored daily sentiment. In production that
// is almost all news coverage, so results say "news sentiment" and never name
// a social network the data does not come from.
const (
	symbolSentimentToolName   = "get_symbol_sentiment"
	trendingSentimentToolName = "get_trending_sentiment"

	symbolSentimentBasis    = "news sentiment"
	trendingSentimentBasis  = "Norviq tracked-symbol news sentiment"
	sentimentUntrackedNote  = "Norviq has no recent sentiment reading for this symbol. Symbols that users hold or watch are picked up by the next daily run."
	sentimentNoCoverageNote = "No recent coverage for this symbol."
	sentimentHistoryNote    = "Daily history is part of Norviq Pro."
	trendingEmptyNote       = "No sentiment readings are available right now."
	sentimentBadSymbol      = "symbol must be a ticker: a letter, then up to 9 letters, digits, dots or dashes, for example AAPL or BRK.B"

	// SentimentHistoryLimit is the most daily readings a Pro result carries.
	SentimentHistoryLimit = 30
	// TrendingSentimentLimit is how many symbols each trending list asks for.
	TrendingSentimentLimit = 10
)

// sentimentToolsPrompt is added to the system prompt of a turn that offers the
// sentiment tools.
const sentimentToolsPrompt = `get_symbol_sentiment and get_trending_sentiment read Norviq's stored sentiment, which comes mostly from news coverage. Attribute a reading exactly as the result's basis and sources say. get_trending_sentiment shows what Norviq's tracked symbols show, not what is trending on any social network. Never quote post text. Norviq has no Stocktwits data: when the user asks for Stocktwits or retail sentiment, say so and offer news sentiment instead.`

// SentimentReading is one daily reading, projected from the insights DTO.
// SourceCounts, themes and post text are never copied.
type SentimentReading struct {
	AsOfDate   string   `json:"asOf"`
	PostCount  int      `json:"postCount"`
	Score      *float64 `json:"score,omitempty"`      // omitted when PostCount == 0
	Label      string   `json:"label,omitempty"`      // omitted when PostCount == 0
	Confidence *float64 `json:"confidence,omitempty"` // omitted when PostCount == 0
	Delta1d    *float64 `json:"delta1d,omitempty"`
	VolumeZ    *float64 `json:"volumeZ,omitempty"`
	// Sources are the non-zero SourceCounts keys, in SourceCounts field order.
	Sources []string `json:"sources"`
}

// SymbolSentimentResult is get_symbol_sentiment's data.
type SymbolSentimentResult struct {
	Symbol  string             `json:"symbol"`
	Tracked bool               `json:"tracked"` // false when the symbol has no recent daily row
	Latest  *SentimentReading  `json:"latest,omitempty"`
	History []SentimentReading `json:"history,omitempty"` // Pro only, newest first, ≤30
}

// TrendingSentimentEntry is one symbol on a trending list.
type TrendingSentimentEntry struct {
	Symbol    string   `json:"symbol"`
	PostCount int      `json:"postCount"`
	Score     *float64 `json:"score,omitempty"`
	Label     string   `json:"label,omitempty"`
	Delta1d   *float64 `json:"delta1d,omitempty"`
}

// TrendingSentimentResult is get_trending_sentiment's data: Norviq's own
// tracked symbols, never a social network's trending list.
type TrendingSentimentResult struct {
	AsOfDate      string                   `json:"asOf,omitempty"`
	MostDiscussed []TrendingSentimentEntry `json:"mostDiscussed"`
	Bullish       []TrendingSentimentEntry `json:"bullish"`
	Bearish       []TrendingSentimentEntry `json:"bearish"`
	BiggestSwings []TrendingSentimentEntry `json:"biggestSwings"`
}

// sentimentToolDefinitions are the sentiment tools. They stay out of
// readToolNames: only a turn with opt.sentiment offers them.
func sentimentToolDefinitions() []ai.Tool {
	return []ai.Tool{
		readTool(symbolSentimentToolName,
			"Norviq's stored news sentiment for one stock: the latest daily reading (score, label, confidence, post count, "+
				"one-day change) and the sources it counts. Attribute it exactly as the result's basis and sources say. Never "+
				"quote post text. If the result has no reading, say so; there is no other source.",
			map[string]ai.Parameter{"symbol": param("string", "Ticker, for example AAPL.")},
			"symbol"),
		readTool(trendingSentimentToolName,
			"What Norviq's own tracked symbols show in stored news sentiment: the most discussed, most bullish, most bearish "+
				"and biggest one-day swings. This is not what is trending on any social network; never present it that way.",
			nil),
	}
}

func isSentimentTool(name string) bool {
	return name == symbolSentimentToolName || name == trendingSentimentToolName
}

// sentimentSymbolShape is insights' symbolPattern: what a tracked symbol
// looks like.
var sentimentSymbolShape = regexp.MustCompile(`^[A-Z][A-Z0-9.\-]{0,9}$`)

// NormalizeSentimentSymbol trims, uppercases and drops a leading "$", as
// insights validates a symbol; ok is false for anything else.
func NormalizeSentimentSymbol(raw string) (string, bool) {
	symbol := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(raw)), "$")
	if !sentimentSymbolShape.MatchString(symbol) {
		return "", false
	}
	return symbol, true
}

// sentimentSources lists the sources a reading counts, in SourceCounts field
// order.
func sentimentSources(c insights.SourceCounts) []string {
	out := []string{}
	for _, s := range []struct {
		name  string
		count int
	}{
		{"x", c.X},
		{"reddit", c.Reddit},
		{"stocktwits", c.Stocktwits},
		{"news", c.News},
		{"investing", c.Investing},
		{"seekingAlpha", c.SeekingAlpha},
	} {
		if s.count > 0 {
			out = append(out, s.name)
		}
	}
	return out
}

func sentimentReading(r insights.SymbolSentimentResponse) SentimentReading {
	out := SentimentReading{
		AsOfDate: r.AsOfDate, PostCount: r.PostCount, Delta1d: r.Delta1d, VolumeZ: r.VolumeZ,
		Sources: sentimentSources(r.SourceCounts),
	}
	if r.PostCount > 0 {
		out.Score, out.Label, out.Confidence = r.Score, r.Label, r.Confidence
	}
	return out
}

// ProjectSymbolSentiment builds get_symbol_sentiment's data from a Batch
// answer for symbol and, for Pro, its History (oldest first, as History
// returns it). A symbol Batch has no entry for is untracked, and carries no
// history.
func ProjectSymbolSentiment(symbol string, batch insights.SymbolSentimentBatchResponse, history []insights.SymbolSentimentResponse) SymbolSentimentResult {
	out := SymbolSentimentResult{Symbol: symbol}
	latest, ok := batch.Symbols[symbol]
	if !ok {
		return out
	}
	reading := sentimentReading(latest)
	out.Tracked, out.Latest = true, &reading
	for i := len(history) - 1; i >= 0 && len(out.History) < SentimentHistoryLimit; i-- {
		out.History = append(out.History, sentimentReading(history[i]))
	}
	return out
}

// ProjectTrendingSentiment builds get_trending_sentiment's data, dropping
// entries with no posts.
func ProjectTrendingSentiment(t insights.TrendingResponse) TrendingSentimentResult {
	var out TrendingSentimentResult
	if t.AsOfDate != nil {
		out.AsOfDate = *t.AsOfDate
	}
	out.MostDiscussed = trendingEntries(t.MostDiscussed)
	out.Bullish = trendingEntries(t.Bullish)
	out.Bearish = trendingEntries(t.Bearish)
	out.BiggestSwings = trendingEntries(t.BiggestSwings)
	return out
}

func trendingEntries(in []insights.TrendingEntry) []TrendingSentimentEntry {
	out := []TrendingSentimentEntry{}
	for _, e := range in {
		if e.PostCount == 0 {
			continue
		}
		out = append(out, TrendingSentimentEntry{Symbol: e.Symbol, PostCount: e.PostCount, Score: e.Score, Label: e.Label, Delta1d: e.Delta1d})
	}
	return out
}

type symbolSentimentToolResult struct {
	SymbolSentimentResult
	Basis string `json:"basis"`
	Note  string `json:"note,omitempty"`
	// HistoryNote says why a reading comes without history. A turn whose plan
	// lookup failed gets it too, since pro is false then.
	HistoryNote string `json:"historyNote,omitempty"`
}

type trendingSentimentToolResult struct {
	TrendingSentimentResult
	Basis string `json:"basis"`
	Note  string `json:"note,omitempty"`
}

// executeSentiment runs a sentiment tool. Callers have already checked that
// this turn offers it; pro is opt.pro, the only way history is asked for.
// A source error is returned, so the turn reports the data as unavailable.
func (r *readTools) executeSentiment(ctx context.Context, name string, args actionArgs, pro bool) (string, error) {
	if name == trendingSentimentToolName {
		if r.src.TrendingSentiment == nil {
			return "", errSourceUnwired
		}
		res, err := r.src.TrendingSentiment(ctx)
		if err != nil {
			return "", err
		}
		out := trendingSentimentToolResult{TrendingSentimentResult: res, Basis: trendingSentimentBasis}
		if len(res.MostDiscussed)+len(res.Bullish)+len(res.Bearish)+len(res.BiggestSwings) == 0 {
			out.Note = trendingEmptyNote
		}
		return untrustedPayload(out)
	}
	if r.src.SymbolSentiment == nil {
		return "", errSourceUnwired
	}
	raw, _ := args.trimmedString("symbol")
	symbol, ok := NormalizeSentimentSymbol(raw)
	if !ok {
		return errorPayload(sentimentBadSymbol), nil
	}
	res, err := r.src.SymbolSentiment(ctx, symbol, pro)
	if err != nil {
		return "", err
	}
	if !pro {
		res.History = nil
	}
	out := symbolSentimentToolResult{SymbolSentimentResult: res, Basis: symbolSentimentBasis}
	switch {
	case !res.Tracked:
		out.Latest, out.History, out.Note = nil, nil, sentimentUntrackedNote
	case res.Latest == nil || res.Latest.PostCount == 0:
		out.Note = sentimentNoCoverageNote
	}
	if !pro && out.Latest != nil {
		out.HistoryNote = sentimentHistoryNote
	}
	return untrustedPayload(out)
}
