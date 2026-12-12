package marketbrief

import (
	"log/slog"
	"testing"

	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/yahoochart"
)

func TestMoversSourceGate(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	spark := yahoochart.New("", nil, logger)

	// The kill switch: off means no source.
	if got := moversSource(Settings{MoversEnabled: "false"}.IsMoversEnabled(), spark, logger); got != nil {
		t.Fatalf("kill switch: %v", got)
	}
	// Default is on, wired to the embedded universe.
	got := moversSource(Settings{}.IsMoversEnabled(), spark, logger)
	y, ok := got.(*yahooMovers)
	if !ok || y.spark != marketdata.SparkSource(spark) || len(y.universe) != 150 {
		t.Fatalf("default: %#v", got)
	}
	// No spark client: a nil interface, not a typed nil.
	if got := moversSource(true, nil, logger); got != nil {
		t.Fatalf("no client: %v", got)
	}
}
