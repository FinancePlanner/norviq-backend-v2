package yahoochart

import (
	"context"
	"net/http"
	"testing"
)

func TestInstrumentTypeReadsChartMeta(t *testing.T) {
	c, last := dailyClient(t, http.StatusOK,
		`{"chart":{"result":[{"meta":{"symbol":"SPY","instrumentType":"ETF"},"timestamp":[],"indicators":{"quote":[{}]}}],"error":null}}`)
	got, err := c.InstrumentType(context.Background(), "SPY")
	if err != nil {
		t.Fatal(err)
	}
	if got != "ETF" {
		t.Errorf("type = %q, want ETF", got)
	}
	if last.Path != "/chart/SPY" || last.Query().Get("range") != "5d" || last.Query().Get("interval") != "1d" {
		t.Errorf("request = %s", last.String())
	}
}

func TestInstrumentTypeUsesTheChartSymbol(t *testing.T) {
	c, last := dailyClient(t, http.StatusOK,
		`{"chart":{"result":[{"meta":{"symbol":"BRK-B","instrumentType":"EQUITY"}}],"error":null}}`)
	got, err := c.InstrumentType(context.Background(), "BRK.B")
	if err != nil || got != "EQUITY" {
		t.Fatalf("type = %q, err = %v", got, err)
	}
	if last.Path != "/chart/BRK-B" {
		t.Errorf("path = %s, want the chart symbol", last.Path)
	}
}

func TestInstrumentTypeUnknownSymbol(t *testing.T) {
	for _, body := range []string{
		`{"chart":{"result":null,"error":{"code":"Not Found","description":"No data found"}}}`,
		`{"chart":{"result":[{"meta":{"symbol":"ZZZZ"}}],"error":null}}`,
		``,
	} {
		c, _ := dailyClient(t, http.StatusNotFound, body)
		got, err := c.InstrumentType(context.Background(), "ZZZZ")
		if err != nil || got != "" {
			t.Errorf("body %q: type = %q, err = %v; want empty, no error", body, got, err)
		}
	}
}

func TestInstrumentTypeRefusedIsAnError(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, 999, http.StatusInternalServerError} {
		c, _ := dailyClient(t, status, `Too Many Requests`)
		if _, err := c.InstrumentType(context.Background(), "SPY"); err == nil {
			t.Errorf("status %d: want an error", status)
		}
	}
}
