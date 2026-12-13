package yahoochart

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"testing"
	"time"
)

var (
	dailyFrom = time.Date(1996, 12, 12, 0, 0, 0, 0, time.UTC)
	dailyTo   = time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
)

// dailyClient serves status and body for every request and records the last
// request's URL.
func dailyClient(t *testing.T, status int, body string) (*Client, *url.URL) {
	t.Helper()
	last := &url.URL{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*last = *r.URL
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL+"/chart/", srv.Client(), slog.New(slog.DiscardHandler)), last
}

// dailyBody is a chart answer with sessions on 2026-12-10 and 2026-12-11.
func dailyBody(symbol, currency, granularity, closes, adjcloses string) string {
	return `{"chart":{"result":[{"meta":{"symbol":"` + symbol + `","currency":"` + currency +
		`","exchangeTimezoneName":"America/New_York","dataGranularity":"` + granularity +
		`"},"timestamp":[1796913000,1796999400],"indicators":{"quote":[{"close":[` + closes +
		`]}],"adjclose":[{"adjclose":[` + adjcloses + `]}]}}],"error":null}}`
}

func TestDailyHistoryRequest(t *testing.T) {
	c, last := dailyClient(t, http.StatusOK, dailyBody("BRK-B", "USD", "1d", "100,101", "100,101"))
	s, err := c.DailyHistory(context.Background(), "BRK.B", dailyFrom, dailyTo)
	if err != nil || s == nil {
		t.Fatalf("%v %v", s, err)
	}
	if last.Path != "/chart/BRK-B" {
		t.Errorf("path %s, want Yahoo's spelling", last.Path)
	}
	want := url.Values{
		"period1":  {strconv.FormatInt(dailyFrom.Unix(), 10)},
		"period2":  {strconv.FormatInt(dailyTo.Unix(), 10)},
		"interval": {"1d"},
	}
	if got := last.Query(); !reflect.DeepEqual(got, want) {
		t.Errorf("query %v, want %v (a range silently returns monthly bars)", got, want)
	}
	if bars := []Bar{{"2026-12-10", 100}, {"2026-12-11", 101}}; !reflect.DeepEqual(s.Bars, bars) {
		t.Errorf("bars %v, want %v", s.Bars, bars)
	}
}

func TestDailyHistoryUsesCloseNotAdjclose(t *testing.T) {
	c, _ := dailyClient(t, http.StatusOK, dailyBody("KO", "USD", "1d", "100,101", "90,91"))
	s, err := c.DailyHistory(context.Background(), "KO", dailyFrom, dailyTo)
	if err != nil || s == nil || s.Bars[0].Close != 100 {
		t.Fatalf("%+v %v, want the split-adjusted close 100", s, err)
	}
}

func TestDailyHistoryPence(t *testing.T) {
	c, _ := dailyClient(t, http.StatusOK, dailyBody("VOD.L", "GBp", "1d", "250,260", "250,260"))
	s, err := c.DailyHistory(context.Background(), "VOD.L", dailyFrom, dailyTo)
	if err != nil || s == nil {
		t.Fatalf("%v %v", s, err)
	}
	if s.Currency == nil || *s.Currency != "GBP" || s.Bars[0].Close != 2.5 || s.Bars[1].Close != 2.6 {
		t.Fatalf("currency %v bars %v, want pounds", s.Currency, s.Bars)
	}
}

func TestDailyHistoryWithoutCurrency(t *testing.T) {
	c, _ := dailyClient(t, http.StatusOK, dailyBody("KO", "", "1d", "100,101", "100,101"))
	s, err := c.DailyHistory(context.Background(), "KO", dailyFrom, dailyTo)
	if err != nil || s == nil || s.Currency != nil || s.Bars[0].Close != 100 {
		t.Fatalf("%+v %v, want a nil currency and closes as sent", s, err)
	}
}

func TestDailyHistoryRejectsUnusableAnswers(t *testing.T) {
	for name, body := range map[string]string{
		"monthly bars": dailyBody("KO", "USD", "1mo", "100,101", "100,101"),
		"other symbol": dailyBody("PEP", "USD", "1d", "100,101", "100,101"),
		"not json":     `<html>slow down</html>`,
	} {
		c, _ := dailyClient(t, http.StatusOK, body)
		if s, err := c.DailyHistory(context.Background(), "KO", dailyFrom, dailyTo); err == nil || s != nil {
			t.Errorf("%s: got %+v, %v, want an error", name, s, err)
		}
	}
}

func TestDailyHistoryUnknown(t *testing.T) {
	c, _ := dailyClient(t, http.StatusNotFound, `{"chart":{"result":null,"error":{"code":"Not Found"}}}`)
	if s, err := c.DailyHistory(context.Background(), "A1I", dailyFrom, dailyTo); s != nil || err != nil {
		t.Fatalf("got %+v, %v, want nothing and no error", s, err)
	}
}

func TestDailyHistoryRateLimited(t *testing.T) {
	c, _ := dailyClient(t, http.StatusTooManyRequests, "Too Many Requests")
	_, err := c.DailyHistory(context.Background(), "KO", dailyFrom, dailyTo)
	var status *StatusError
	if !errors.As(err, &status) || status.Code != http.StatusTooManyRequests {
		t.Fatalf("got %v, want a StatusError with code 429", err)
	}
}

func TestChartSymbol(t *testing.T) {
	for in, want := range map[string]string{
		"BRK.B": "BRK-B", "bf.a": "BF-A", "BRK-B": "BRK-B", "VOD.L": "VOD.L",
		"NOVO-B.CO": "NOVO-B.CO", "AAPL": "AAPL", ".B": ".B",
	} {
		if got := ChartSymbol(in); got != want {
			t.Errorf("ChartSymbol(%q) = %q, want %q", in, got, want)
		}
	}
	if got := ChartSymbol(" aapl "); got != "AAPL" {
		t.Errorf("surrounding spaces: got %q", got)
	}
}
