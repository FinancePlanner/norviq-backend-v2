package yahoochart

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func readSparkFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The fixtures are real answers for AAPL, NFLX, BRK-B and an unknown symbol
// after the 2026-12-11 close. Finnhub's quote that day: AAPL c 338.65,
// pc 341.43.
func TestParseSparkFixtures(t *testing.T) {
	one, err := ParseSpark(readSparkFixture(t, "spark-1d-2026-12-11.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 3 {
		t.Fatalf("unknown symbol must be absent: %v", reflect.ValueOf(one).MapKeys())
	}
	a := one["AAPL"]
	if a.ChartPreviousClose != 341.43 || !reflect.DeepEqual(a.Closes, []float64{338.65}) || !reflect.DeepEqual(a.Timestamps, []int64{1796999400}) {
		t.Fatalf("AAPL 1d: %+v", a)
	}
	five, err := ParseSpark(readSparkFixture(t, "spark-5d-2026-12-11.json"))
	if err != nil {
		t.Fatal(err)
	}
	b := five["BRK-B"]
	if len(b.Closes) != 5 || b.Closes[3] != 563.55 || b.Closes[4] != 560.72 {
		t.Fatalf("BRK-B 5d: %+v", b)
	}
	// Yahoo's 5d series can skip a session (NFLX has no 12-08 bar).
	if n := five["NFLX"]; len(n.Closes) != 4 || n.Closes[2] != 59.99 {
		t.Fatalf("NFLX 5d: %+v", n)
	}
}

func TestParseSparkDropsNullCloses(t *testing.T) {
	got, err := ParseSpark([]byte(`{"X":{"symbol":"X","timestamp":[1,2,3],"close":[10,null,12],"chartPreviousClose":null}}`))
	if err != nil {
		t.Fatal(err)
	}
	x := got["X"]
	if !reflect.DeepEqual(x.Timestamps, []int64{1, 3}) || !reflect.DeepEqual(x.Closes, []float64{10, 12}) || x.ChartPreviousClose != 0 {
		t.Fatalf("%+v", x)
	}
}

func TestParseSparkErrorShape(t *testing.T) {
	if _, err := ParseSpark([]byte(`{"spark":{"result":null,"error":{"code":"Bad Request"}}}`)); err == nil {
		t.Fatal("error shape must fail")
	}
	if _, err := ParseSpark([]byte(`Too Many Requests`)); err == nil {
		t.Fatal("non-JSON must fail")
	}
}

func TestSparkAgainstStub(t *testing.T) {
	body := readSparkFixture(t, "spark-1d-2026-12-11.json")
	var gotPath, gotQuery, gotUA string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotUA = r.URL.Path, r.URL.RawQuery, r.Header.Get("User-Agent")
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write(body)
		} else {
			_, _ = w.Write([]byte("Too Many Requests"))
		}
	}))
	defer srv.Close()
	c := New(srv.URL+"/v8/finance/chart/", srv.Client(), slog.New(slog.DiscardHandler))

	got, err := c.Spark(context.Background(), []string{"AAPL", "BRK-B"}, "1d")
	if err != nil || len(got) != 3 {
		t.Fatalf("%v %v", got, err)
	}
	if gotPath != "/v8/finance/spark" || gotQuery != "symbols=AAPL,BRK%2DB&range=1d&interval=1d" || gotUA != UserAgent {
		t.Fatalf("path %q query %q ua %q", gotPath, gotQuery, gotUA)
	}

	status = http.StatusTooManyRequests
	if _, err := c.Spark(context.Background(), []string{"AAPL"}, "1d"); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("429 must fail: %v", err)
	}
}

func TestSparkLimits(t *testing.T) {
	c := New("http://127.0.0.1:1/v8/finance/chart/", http.DefaultClient, slog.New(slog.DiscardHandler))
	if got, err := c.Spark(context.Background(), nil, "1d"); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	many := make([]string, SparkMaxSymbols+1)
	for i := range many {
		many[i] = "S"
	}
	if _, err := c.Spark(context.Background(), many, "1d"); err == nil {
		t.Fatal("more than SparkMaxSymbols must fail before any request")
	}
}
