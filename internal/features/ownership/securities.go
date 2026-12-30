package ownership

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/platform/edgar"
	"norviq-api/internal/store/ownershipdb"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The kinds a security is stored under.
const (
	KindCommon  = "common"
	KindADR     = "adr"
	KindETF     = "etf"
	KindOther   = "other"
	KindUnknown = "unknown" // OpenFIGI does not know the code
)

// Security is the stock behind a 13F security code. Symbol is empty when the
// code is unknown, and CIK is 0 when the SEC lists no company for the symbol.
type Security struct {
	CUSIP, Symbol, Name, Kind string
	CIK                       int64
}

const (
	figiURL    = "https://api.openfigi.com/v3/mapping"
	tickersURL = "https://www.sec.gov/files/company_tickers_exchange.json"
	// OpenFIGI allows more jobs a request, and more requests, with a key.
	figiJobs      = 10
	figiGap       = 2500 * time.Millisecond
	figiKeyedJobs = 100
	figiKeyedGap  = 300 * time.Millisecond
	// The first wait, which doubles up to figiMaxWait. Six attempts wait ten
	// minutes in all: far longer than OpenFIGI's one minute window, so that a
	// network that is away for a while does not end the import either.
	figiRetryWait = 20 * time.Second
	figiMaxWait   = 5 * time.Minute
	figiAttempts  = 6
	// A code OpenFIGI did not know may be listed later, and a known one may be
	// renamed.
	askUnknownAfter = 30 * 24 * time.Hour
	askKnownAfter   = 180 * 24 * time.Hour
)

// SecuritiesSettings configures Securities. Zero values take the live services.
type SecuritiesSettings struct {
	APIKey     string // OpenFIGI's; optional
	FigiURL    string
	TickersURL string
	HTTP       *http.Client // for OpenFIGI
	SEC        *edgar.Client
	// Gap is the wait between OpenFIGI requests, RetryWait the first one after
	// a busy answer that names no wait.
	Gap, RetryWait time.Duration
	Now            func() time.Time
	Log            *slog.Logger
}

// Securities matches 13F security codes to stocks and remembers the answers.
// Codes never appear in its errors or log lines.
type Securities struct {
	q    *ownershipdb.Queries
	s    SecuritiesSettings
	jobs int
}

// NewSecurities builds a Securities on db.
func NewSecurities(db *pgxpool.Pool, s SecuritiesSettings) *Securities {
	jobs, gap := figiJobs, figiGap
	if s.APIKey != "" {
		jobs, gap = figiKeyedJobs, figiKeyedGap
	}
	if s.FigiURL == "" {
		s.FigiURL = figiURL
	}
	if s.TickersURL == "" {
		s.TickersURL = tickersURL
	}
	if s.HTTP == nil {
		s.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if s.SEC == nil {
		s.SEC = edgar.New(edgar.Settings{})
	}
	if s.Gap == 0 {
		s.Gap = gap
	}
	if s.RetryWait == 0 {
		s.RetryWait = figiRetryWait
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
	return &Securities{q: ownershipdb.New(db), s: s, jobs: jobs}
}

// Resolve returns the stock behind each code, asking OpenFIGI, in the order
// given, about those not stored yet or stored too long ago. A stock it no longer
// knows keeps what was stored. Every batch is saved as it arrives, so a stopped
// run continues where it was. A code OpenFIGI answers with an error is asked
// again next time, and left out if nothing was stored for it. A stored stock
// without a company is looked up in the SEC's ticker file again. refused is how
// many codes were answered with an error.
//
// A code with a wrong check digit is a typing mistake in a filing. It comes back
// as no stock, and is neither asked about, which would be refused every time,
// nor stored.
func (s *Securities) Resolve(ctx context.Context, cusips []string) (found map[string]Security, refused int, err error) {
	out := make(map[string]Security, len(cusips))
	valid := make([]string, 0, len(cusips))
	for _, c := range cusips {
		if validCode(c) {
			valid = append(valid, c)
		} else {
			out[c] = Security{CUSIP: c, Kind: KindOther}
		}
	}
	if len(out) > 0 {
		s.s.Log.InfoContext(ctx, "ownership: codes with a wrong check digit", "count", len(out))
	}
	cusips = valid
	rows, err := s.q.Securities(ctx, cusips)
	if err != nil {
		return nil, 0, fmt.Errorf("read securities: %w", err)
	}
	// old holds the matches to ask about again, checked when they were.
	old := map[string]Security{}
	checked := map[string]time.Time{}
	now := s.s.Now()
	unlisted := false // a stored stock has no company
	for i := range rows {
		r := &rows[i]
		sec := Security{CUSIP: r.Cusip, Symbol: deref(r.Symbol), Name: deref(r.Name), Kind: deref(r.Kind), CIK: deref(r.Cik)}
		checked[r.Cusip] = r.CheckedAt
		unlisted = unlisted || (sec.Symbol != "" && sec.CIK == 0)
		after := askKnownAfter
		if sec.Kind == KindUnknown {
			after = askUnknownAfter
		}
		if r.CheckedAt.Before(now.Add(-after)) {
			old[r.Cusip] = sec
			continue
		}
		out[r.Cusip] = sec
	}
	var missing []string
	seen := make(map[string]bool, len(cusips))
	for _, c := range cusips {
		if _, ok := out[c]; !ok && !seen[c] {
			missing = append(missing, c)
		}
		seen[c] = true
	}
	if len(missing) == 0 && !unlisted {
		return out, refused, nil
	}

	ciks, err := s.tickers(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("SEC ticker file: %w", err)
	}
	for _, matches := range []map[string]Security{out, old} {
		for code, sec := range matches {
			if sec.CIK != 0 || sec.Symbol == "" || ciks[sec.Symbol] == 0 {
				continue
			}
			sec.CIK = ciks[sec.Symbol]
			if err := s.store(ctx, sec, checked[code]); err != nil {
				return nil, 0, err
			}
			matches[code] = sec
		}
	}
	n := 0
	for batch := range slices.Chunk(missing, s.jobs) {
		if n++; n > 1 {
			if err := wait(ctx, s.s.Gap); err != nil {
				return nil, 0, err
			}
		}
		answers, err := s.ask(ctx, batch)
		if err != nil {
			return nil, 0, fmt.Errorf("OpenFIGI batch %d: %w", n, err)
		}
		for i, a := range answers {
			before, stored := old[batch[i]]
			if a.Error != "" {
				refused++
				if stored {
					out[batch[i]] = before
				}
				continue
			}
			sec := a.security(batch[i])
			if sec.Kind == KindUnknown && stored && before.Kind != KindUnknown {
				sec = before
			}
			switch {
			case stored && before.CIK != 0 && sec.Symbol == before.Symbol:
				sec.CIK = before.CIK
			case sec.Symbol != "":
				sec.CIK = ciks[sec.Symbol]
			}
			if err := s.store(ctx, sec, s.s.Now()); err != nil {
				return nil, 0, err
			}
			out[sec.CUSIP] = sec
		}
	}
	if refused > 0 {
		s.s.Log.WarnContext(ctx, "ownership: OpenFIGI refused codes", "count", refused)
	}
	return out, refused, nil
}

// validCode reports whether code is nine characters and the last one is the
// check digit of the others.
func validCode(code string) bool {
	if len(code) != 9 {
		return false
	}
	digit, ok := checkDigit(code[:8])
	return ok && code[8] == digit
}

// checkDigit is the ninth character of a CUSIP or CINS code, from its first
// eight. ok is false when one of them cannot be in a code.
func checkDigit(eight string) (digit byte, ok bool) {
	sum := 0
	for i := range len(eight) {
		var v int
		switch c := eight[i]; {
		case c >= '0' && c <= '9':
			v = int(c - '0')
		case c >= 'A' && c <= 'Z':
			v = int(c-'A') + 10
		case c == '*':
			v = 36
		case c == '@':
			v = 37
		case c == '#':
			v = 38
		default:
			return 0, false
		}
		if i%2 == 1 {
			v *= 2
		}
		sum += v/10 + v%10
	}
	return "0123456789"[(10-sum%10)%10], true
}

func (s *Securities) store(ctx context.Context, sec Security, checkedAt time.Time) error {
	if err := s.q.UpsertSecurity(ctx, ownershipdb.UpsertSecurityParams{
		Cusip: sec.CUSIP, Symbol: ref(sec.Symbol), Name: ref(sec.Name), Kind: &sec.Kind,
		Cik: ref(sec.CIK), CheckedAt: checkedAt,
	}); err != nil {
		return fmt.Errorf("store security: %w", err)
	}
	return nil
}

type figiJob struct {
	IDType   string `json:"idType"`
	IDValue  string `json:"idValue"`
	ExchCode string `json:"exchCode"`
}

type figiAnswer struct {
	Data []struct {
		Ticker       string `json:"ticker"`
		Name         string `json:"name"`
		SecurityType string `json:"securityType"`
	} `json:"data"`
	Error string `json:"error"`
}

// security is the first match that has a ticker, or an unknown code.
func (a figiAnswer) security(cusip string) Security {
	for _, m := range a.Data {
		if m.Ticker == "" {
			continue
		}
		kind := KindOther
		switch m.SecurityType {
		case "Common Stock", "REIT", "MLP", "NY Reg Shrs":
			kind = KindCommon
		case "ADR":
			kind = KindADR
		case "ETP":
			kind = KindETF
		}
		return Security{CUSIP: cusip, Symbol: symbolOf(m.Ticker), Name: m.Name, Kind: kind}
	}
	return Security{CUSIP: cusip, Kind: KindUnknown}
}

// symbolOf writes a ticker the way it is stored: BRK/B and BRK-B are BRK.B.
func symbolOf(ticker string) string {
	return strings.NewReplacer("/", ".", "-", ".").Replace(strings.ToUpper(ticker))
}

// ask sends one batch, trying again after a busy answer, a server error, a
// network error or an answer that does not fit the batch.
func (s *Securities) ask(ctx context.Context, cusips []string) ([]figiAnswer, error) {
	jobs := make([]figiJob, len(cusips))
	for i, c := range cusips {
		jobs[i] = figiJob{IDType: "ID_CUSIP", IDValue: c, ExchCode: "US"}
		// A code that starts with a letter is a foreign issuer's CINS.
		if c != "" && (c[0] < '0' || c[0] > '9') {
			jobs[i].IDType = "ID_CINS"
		}
	}
	body, err := json.Marshal(jobs)
	if err != nil {
		return nil, err
	}
	backoff := s.s.RetryWait
	for attempt := 1; ; attempt++ {
		status, header, answer, err := s.post(ctx, body)
		if err == nil && status == http.StatusOK {
			var answers []figiAnswer
			err = json.Unmarshal(answer, &answers)
			if err == nil && len(answers) == len(jobs) {
				return answers, nil
			}
			// Seen once in 900 batches: one answer for ten jobs. The same batch
			// was fine the next time.
			if err == nil {
				err = fmt.Errorf("%d answers for %d jobs", len(answers), len(jobs))
			}
		}
		again := err != nil || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
		if err == nil {
			err = fmt.Errorf("status %d", status)
		}
		if !again || attempt == figiAttempts || ctx.Err() != nil {
			return nil, err
		}
		pause := backoff
		for _, name := range []string{"Retry-After", "ratelimit-reset"} {
			if n, err := strconv.Atoi(header.Get(name)); err == nil && n > 0 {
				pause = min(time.Duration(n)*time.Second, figiMaxWait)
				break
			}
		}
		if err := wait(ctx, pause); err != nil {
			return nil, err
		}
		backoff = min(backoff*2, figiMaxWait)
	}
}

// post makes one mapping request. The body of an answer other than 200 is not
// returned, because it may repeat the codes.
func (s *Securities) post(ctx context.Context, body []byte) (status int, header http.Header, answer []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.s.FigiURL, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if s.s.APIKey != "" {
		req.Header.Set("X-OPENFIGI-APIKEY", s.s.APIKey)
	}
	resp, err := s.s.HTTP.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) // keeps the connection
		return resp.StatusCode, resp.Header, nil, nil
	}
	answer, err = io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, answer, err
}

// tickers maps each symbol in the SEC's ticker file to its company.
func (s *Securities) tickers(ctx context.Context) (map[string]int64, error) {
	body, err := s.s.SEC.Get(ctx, s.s.TickersURL)
	if err != nil {
		return nil, err
	}
	var file struct {
		Fields []string `json:"fields"`
		Data   [][]any  `json:"data"`
	}
	if err := json.Unmarshal(body, &file); err != nil {
		return nil, err
	}
	cik, ticker := slices.Index(file.Fields, "cik"), slices.Index(file.Fields, "ticker")
	out := make(map[string]int64, len(file.Data))
	for _, row := range file.Data {
		if cik < 0 || ticker < 0 || max(cik, ticker) >= len(row) {
			continue
		}
		number, _ := row[cik].(float64)
		symbol, _ := row[ticker].(string)
		if symbol = symbolOf(symbol); symbol != "" && number > 0 && out[symbol] == 0 {
			out[symbol] = int64(number)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no tickers in the file")
	}
	return out, nil
}

func wait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// deref is the value of a nullable column, or its zero value.
func deref[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

// ref stores a zero value as null.
func ref[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}
