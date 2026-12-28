// Package receipts ports ReceiptsController (fiscal QR parse, photo OCR,
// batch scan) and ReceiptImportController (commit reviewed drafts).
package receipts

import (
	"norviq-api/internal/features/expenseimport"
)

// Receipt sources (ReceiptSource).
const (
	SourceQR  = "qr"
	SourceOCR = "ocr"
)

// VATLine is ReceiptVATLine.
type VATLine struct {
	Rate   string   `json:"rate"`
	Base   *float64 `json:"base,omitempty"`
	Amount *float64 `json:"amount,omitempty"`
}

// LineItem is ReceiptLineItem.
type LineItem struct {
	Description string   `json:"description"`
	Amount      float64  `json:"amount"`
	Quantity    *float64 `json:"quantity,omitempty"`
}

// Draft is ReceiptDraft. VATLines and LineItems are never nil.
type Draft struct {
	Merchant   *string    `json:"merchant,omitempty"`
	Total      *float64   `json:"total,omitempty"`
	Currency   *string    `json:"currency,omitempty"`
	Date       *string    `json:"date,omitempty"`
	TaxID      *string    `json:"taxId,omitempty"`
	TaxTotal   *float64   `json:"taxTotal,omitempty"`
	VATLines   []VATLine  `json:"vatLines"`
	LineItems  []LineItem `json:"lineItems"`
	Confidence float64    `json:"confidence"`
	Source     string     `json:"source"`
	RawPayload *string    `json:"rawPayload,omitempty"`
	// modelPillar is the photo model's guess. It only feeds the suggestion.
	modelPillar *string
}

// BasisHistory marks a suggestion taken from the user's own past expenses,
// BasisModel one that the photo model guessed.
const (
	BasisHistory = "history"
	BasisModel   = "model"
)

// Suggestion is the pillar, and the category when there is one, that a
// scanned receipt probably belongs to. The user can always change it.
type Suggestion struct {
	Pillar       string  `json:"pillar"`
	CategoryID   *string `json:"categoryId,omitempty"`
	CategoryName *string `json:"categoryName,omitempty"`
	Basis        string  `json:"basis"` // "history" | "model"
}

// DraftResponse is ReceiptDraftResponse, plus v2's suggestion.
type DraftResponse struct {
	Recognized bool        `json:"recognized"`
	Draft      *Draft      `json:"draft,omitempty"`
	Suggestion *Suggestion `json:"suggestion,omitempty"`
}

// suggestionRequest is what a client that read the receipt itself sends:
// never the QR text, which can hold the buyer's tax number.
type suggestionRequest struct {
	TaxID    *string `json:"taxId"`
	Merchant *string `json:"merchant"`
}

type suggestionResponse struct {
	Suggestion *Suggestion `json:"suggestion,omitempty"`
}

// BatchScanResponse is ReceiptBatchScanResponse.
type BatchScanResponse struct {
	Results []DraftResponse `json:"results"`
}

// parseQRRequest is ReceiptParseQRRequest.
type parseQRRequest struct {
	Payload string `json:"payload"`
}

// splitMode is ExpenseSplitMode.
type splitMode string

func (splitMode) SwiftEnum() (string, []string, bool) {
	return "ExpenseSplitMode", []string{"personal", "shared"}, false
}

// receiptSource is ExpenseReceiptSource.
type receiptSource string

func (receiptSource) SwiftEnum() (string, []string, bool) {
	return "ExpenseReceiptSource", []string{SourceQR, SourceOCR}, false
}

// receiptMetadata is ExpenseReceiptMetadata (synthesized Codable).
type receiptMetadata struct {
	Source        receiptSource `json:"source"`
	Merchant      *string       `json:"merchant"`
	TaxIdentifier *string       `json:"taxIdentifier"`
	IssuedOn      *string       `json:"issuedOn"`
	Currency      *string       `json:"currency"`
	Total         *float64      `json:"total"`
	VatTotal      *float64      `json:"vatTotal"`
}

// expenseRequest is StockPlanShared.ExpenseRequest's init(from:): splitMode
// and userSharePercent are decodeIfPresent with defaults applied after.
type expenseRequest struct {
	Title            string               `json:"title"`
	Amount           float64              `json:"amount"`
	Pillar           expenseimport.Pillar `json:"pillar"`
	OccurredOn       string               `json:"occurredOn"`
	LinkedPlanItemID *string              `json:"linkedPlanItemId"`
	CategoryID       *string              `json:"categoryId"`
	SplitMode        *splitMode           `json:"splitMode"`
	UserSharePercent *float64             `json:"userSharePercent"`
	ForeignAmount    *float64             `json:"foreignAmount"`
	ForeignCurrency  *string              `json:"foreignCurrency"`
	ExchangeRate     *float64             `json:"exchangeRate"`
	Notes            *string              `json:"notes"`
	ReceiptMetadata  *receiptMetadata     `json:"receiptMetadata"`
}

// importItem is ReceiptImportItem.
type importItem struct {
	ExternalID *string        `json:"externalId"`
	Expense    expenseRequest `json:"expense"`
}

// commitRequest is ReceiptImportCommitRequest.
type commitRequest struct {
	Items []importItem `json:"items"`
}

// RowError is ReceiptImportRowError.
type RowError struct {
	Index   int    `json:"index"`
	Message string `json:"message"`
}

// CommitResponse is ReceiptImportCommitResponse.
type CommitResponse struct {
	Imported      int        `json:"imported"`
	Skipped       int        `json:"skipped"`
	Failed        int        `json:"failed"`
	MonthsTouched []string   `json:"monthsTouched"`
	Errors        []RowError `json:"errors"`
}
