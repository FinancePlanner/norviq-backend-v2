package dips

// ListDTO is the body of GET /v1/dips.
type ListDTO struct {
	AsOf  *string   `json:"asOf"` // newest day among ready items; null without one
	Items []ItemDTO `json:"items"`
}

// ItemDTO is one held or watched symbol.
type ItemDTO struct {
	Symbol      string       `json:"symbol"`
	StockID     *string      `json:"stockId,omitempty"` // holdings only
	Name        *string      `json:"name,omitempty"`
	Status      string       `json:"status"`
	AsOf        *string      `json:"asOf,omitempty"`
	Close       *float64     `json:"close,omitempty"`
	Currency    *string      `json:"currency,omitempty"`
	Sessions    int          `json:"sessions"`
	Distances   DistancesDTO `json:"distances"` // every key present, null when unknown
	Trend       []float64    `json:"trend"`     // never null
	CadenceZone *string      `json:"cadenceZone,omitempty"`
}

// DistancesDTO is marketdata.DipDistances on the wire: the fields must match
// it in name and order.
type DistancesDTO struct {
	SMA200  *float64 `json:"sma200"`
	SMA100  *float64 `json:"sma100"`
	SMA50   *float64 `json:"sma50"`
	SMA10   *float64 `json:"sma10"`
	High52W *float64 `json:"high52w"`
	D1      *float64 `json:"d1"`
	W1      *float64 `json:"w1"`
	M1      *float64 `json:"m1"`
	M3      *float64 `json:"m3"`
	M6      *float64 `json:"m6"`
	Y1      *float64 `json:"y1"`
}
