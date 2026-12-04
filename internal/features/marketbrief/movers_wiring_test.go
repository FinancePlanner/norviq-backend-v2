package marketbrief

import (
	"errors"
	"log/slog"
	"testing"

	"norviq-api/internal/platform/marketdata"
)

func TestMoversSourceGate(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	withFMP := &marketdata.Service{FMP: &marketdata.FMP{}}
	noFMP := &marketdata.Service{}
	load := func(svc *marketdata.Service, err error) func() (*marketdata.Service, error) {
		return func() (*marketdata.Service, error) { return svc, err }
	}

	// The kill switch: off means no source, and the service is never loaded.
	off := Settings{MoversEnabled: "false"}
	loaded := false
	if got := moversSource(off.IsMoversEnabled(), func() (*marketdata.Service, error) {
		loaded = true
		return withFMP, nil
	}, logger); got != nil || loaded {
		t.Fatalf("kill switch: source %v, loaded %v", got, loaded)
	}
	// Default is on.
	if got := moversSource(Settings{}.IsMoversEnabled(), load(withFMP, nil), logger); got != withFMP {
		t.Fatalf("default: %v", got)
	}
	// No FMP key: no source, and a nil interface (not a typed nil).
	if got := moversSource(true, load(noFMP, nil), logger); got != nil {
		t.Fatalf("missing FMP key: %v", got)
	}
	// The service failing to load leaves it off too.
	if got := moversSource(true, load(nil, errors.New("boom")), logger); got != nil {
		t.Fatalf("load error: %v", got)
	}
}
