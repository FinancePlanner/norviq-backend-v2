package networth

import "norviq-api/internal/features/portfolio"

// Response is GET /v1/net-worth. Every amount is in Currency, the display
// currency. Latest and Components come from one cross-portfolio run, and
// Components sum exactly to Latest.Value; History is the stored daily series.
type Response struct {
	Currency string               `json:"currency"`
	Fx       portfolio.Provenance `json:"fx"`
	// FxMissing is the run's: currencies with no rate today, left out of
	// Latest and Components (sorted); omitted when empty.
	FxMissing []string `json:"fxMissing,omitempty"`
	// Unpriced is the run's: symbols with a holding left out of Latest and
	// Components for want of a quote or stored close (sorted); omitted when
	// empty.
	Unpriced []string `json:"unpriced,omitempty"`
	// HistoryFxMissing is every currency left out anywhere in the history
	// window, dropped days included (sorted); omitted when empty.
	HistoryFxMissing      []string    `json:"historyFxMissing,omitempty"`
	DisplayCurrencySource string      `json:"displayCurrencySource"`
	Latest                Latest      `json:"latest"`
	History               []Point     `json:"history"`
	Components            []Component `json:"components"`
}

// Latest is today's live value: holdings plus cash.
type Latest struct {
	Value float64 `json:"value"`
	// AsOf is the run's date (YYYY-MM-DD), as the portfolio summary's.
	AsOf string `json:"asOf"`
}

// Point is one stored day of the history.
type Point struct {
	Date  string  `json:"date"`
	Value float64 `json:"value"`
	// Converted is false when any row of the day was captured unconverted
	// (before FX valuation): such a value is a raw sum across currencies.
	Converted bool `json:"converted"`
	// FxMissing is the currencies left out of this point's value for want of
	// a rate (sorted); omitted when none.
	FxMissing []string `json:"fxMissing,omitempty"`
}

// Component is one part of Latest.Value: investments, then cash.
type Component struct {
	Kind     string  `json:"kind"`
	Value    float64 `json:"value"`
	Currency string  `json:"currency"`
}
