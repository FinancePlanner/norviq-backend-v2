// Package datameta holds the source line that every data section of the API
// carries, so the apps can show source, date and freshness in one line.
package datameta

import "norviq-api/internal/apijson"

// Cadence is how often a source publishes. Clients must accept unknown values.
type Cadence string

// The cadences sources publish at.
const (
	Intraday     Cadence = "intraday"
	Daily        Cadence = "daily"
	TwiceMonthly Cadence = "twice-monthly"
	Monthly      Cadence = "monthly"
	Quarterly    Cadence = "quarterly"
	Static       Cadence = "static"
)

// Meta says where a data section comes from and how fresh it is.
type Meta struct {
	Source    string `json:"source"`
	SourceURL string `json:"sourceUrl,omitempty"`
	// AsOf is the date the data describes, as YYYY-MM-DD.
	AsOf      string       `json:"asOf"`
	UpdatedAt apijson.Time `json:"updatedAt"`
	Cadence   Cadence      `json:"cadence"`
	Stale     bool         `json:"stale"`
	Notice    string       `json:"notice,omitempty"`
}
