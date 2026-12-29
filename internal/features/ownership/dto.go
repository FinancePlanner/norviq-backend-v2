package ownership

import "norviq-api/internal/platform/datameta"

// What is known about a symbol. Every value but the first comes with no numbers.
const (
	coverageCovered          = "covered"
	coveragePending          = "pending" // nothing imported yet
	coverageRegionNotCovered = "region_not_covered"
	coverageTooFewFilers     = "too_few_filers"
	coverageUnknownSymbol    = "unknown_symbol" // it may exist, with too few filers to be matched
)

// What a holder did in the newest quarter.
const (
	stateOpened       = "opened"
	stateAdded        = "added"
	stateReduced      = "reduced"
	stateExited       = "exited"
	stateUnchanged    = "unchanged"
	stateDidNotReport = "did_not_report"
)

// Why a percentage is missing or looks odd.
const (
	noteUnequalClasses    = "unequal_classes"
	noteUnitsDiffer       = "units_differ"
	noteShareCountMissing = "share_count_missing"
	noteAbove100          = "above_100"
)

const (
	insightAddedPriceFell   = "added_price_fell"
	insightAddedPriceRose   = "added_price_rose"
	insightReducedPriceFell = "reduced_price_fell"
	insightReducedPriceRose = "reduced_price_rose"
)

const (
	statusPending = "pending"
	statusReady   = "ready"
)

// overviewDTO is GET /v1/ownership/overview.
type overviewDTO struct {
	Status  string         `json:"status"`
	Yours   []stockLine    `json:"yours"`
	Added   []stockLine    `json:"added"`
	Reduced []stockLine    `json:"reduced"`
	Meta    *datameta.Meta `json:"meta,omitempty"`
}

// stockLine is one stock in a list. Added and Reduced count managers.
type stockLine struct {
	Symbol        string   `json:"symbol"`
	Name          *string  `json:"name,omitempty"`
	Coverage      string   `json:"coverage"`
	ChangePercent *float64 `json:"changePercent,omitempty"`
	Added         *int32   `json:"added,omitempty"`
	Reduced       *int32   `json:"reduced,omitempty"`
}

// stockDTO is GET /v1/ownership/stocks/{symbol}.
type stockDTO struct {
	Symbol       string           `json:"symbol"`
	Name         *string          `json:"name,omitempty"`
	Coverage     string           `json:"coverage"`
	Period       string           `json:"period,omitempty"`
	Institutions *institutionsDTO `json:"institutions,omitempty"`
	Company      *companyDTO      `json:"company,omitempty"`
	Price        *priceDTO        `json:"price,omitempty"`
	Insight      string           `json:"insight,omitempty"`
	Note         string           `json:"note,omitempty"`
	Meta         *datameta.Meta   `json:"meta,omitempty"`
}

type institutionsDTO struct {
	Shares           int64          `json:"shares"`
	PercentOfCompany *float64       `json:"percentOfCompany,omitempty"`
	ValueUSD         *float64       `json:"valueUsd,omitempty"`
	Filers           int32          `json:"filers"`
	ChangePercent    *float64       `json:"changePercent,omitempty"`
	Added            *int32         `json:"added,omitempty"`
	Reduced          *int32         `json:"reduced,omitempty"`
	Opened           *int32         `json:"opened,omitempty"`
	Exited           *int32         `json:"exited,omitempty"`
	DidNotReport     *int32         `json:"didNotReport,omitempty"`
	History          []periodShares `json:"history"`
}

type periodShares struct {
	Period string `json:"period"`
	Shares int64  `json:"shares"`
}

type companyDTO struct {
	SharesOutstanding int64    `json:"sharesOutstanding"`
	AsOf              string   `json:"asOf,omitempty"`
	SourceURL         string   `json:"sourceUrl,omitempty"`
	Symbols           []string `json:"symbols"`
}

type priceDTO struct {
	AtPeriodEnd   float64       `json:"atPeriodEnd"`
	Latest        float64       `json:"latest"`
	ChangePercent float64       `json:"changePercent"`
	Meta          datameta.Meta `json:"meta"`
}

// holdersDTO is GET /v1/ownership/stocks/{symbol}/holders.
type holdersDTO struct {
	Symbol      string         `json:"symbol"`
	Coverage    string         `json:"coverage"`
	Period      string         `json:"period,omitempty"`
	Holders     []holderDTO    `json:"holders"`
	TotalFilers *int32         `json:"totalFilers,omitempty"`
	Meta        *datameta.Meta `json:"meta,omitempty"`
}

// holderDTO is one manager. Shares is nil when it did not report.
type holderDTO struct {
	Name             string        `json:"name"`
	Shares           *int64        `json:"shares,omitempty"`
	PercentOfCompany *float64      `json:"percentOfCompany,omitempty"`
	ChangeShares     *int64        `json:"changeShares,omitempty"`
	State            string        `json:"state,omitempty"`
	BookPercent      *float64      `json:"bookPercent,omitempty"`
	History          []holderPoint `json:"history"`
}

// holderPoint is one quarter of a holder; Shares is null when it did not report.
type holderPoint struct {
	Period string `json:"period"`
	Shares *int64 `json:"shares"`
}
