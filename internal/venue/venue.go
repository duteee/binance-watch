// Package venue implements the isolated exchange interface for USDT pairs.
// It does not read credentials, run a strategy, choose size or retry writes.
package venue

import (
	"context"
	"errors"
)

type Leg string

const (
	Borrow     Leg = "BORROW"
	Repay      Leg = "REPAY"
	MarginSell Leg = "MARGIN_SELL"
	MarginBuy  Leg = "MARGIN_BUY"
	PerpBuy    Leg = "PERP_BUY"
	PerpSell   Leg = "PERP_SELL"
)

// ErrUnknown requires reconciliation, never automatic re-submission.
var ErrUnknown = errors.New("交易结果未确认")

type Request struct {
	ID     string  `json:"id"` // unique client order ID or local journal ID
	Symbol string  `json:"symbol"`
	Leg    Leg     `json:"leg"`
	Qty    float64 `json:"qty"`
	Limit  float64 `json:"limit"`
	TimeMS int64   `json:"timeMs"`
	TxID   string  `json:"txId,omitempty"` // verified exchange ID for a loan lookup only
}

type Result struct {
	ID        string             `json:"id"` // exchange order ID or loan transaction ID
	Qty       float64            `json:"qty"`
	Price     float64            `json:"price"`
	Fee       float64            `json:"fee"`
	FeeAsset  string             `json:"feeAsset,omitempty"`
	Note      string             `json:"note,omitempty"`
	Fees      map[string]float64 `json:"fees,omitempty"`
	FeesKnown bool               `json:"feesKnown"`
}

// Snapshot is specific to one cross margin asset and the corresponding
// one-way USDT perpetual. Prices and account limits are denominated in USDT.
// Order quantities, borrowing limits, liability and position are base units.
type Snapshot struct {
	Symbol           string             `json:"symbol"`
	TimeMS           int64              `json:"timeMs"`
	PerpAsk          float64            `json:"perpAsk"`
	PerpBid          float64            `json:"perpBid"`
	SpotAsk          float64            `json:"spotAsk"`
	SpotBid          float64            `json:"spotBid"`
	PerpAskQty       float64            `json:"perpAskQty"`
	PerpBidQty       float64            `json:"perpBidQty"`
	SpotAskQty       float64            `json:"spotAskQty"`
	SpotBidQty       float64            `json:"spotBidQty"`
	PerpStep         float64            `json:"perpStep"`
	SpotStep         float64            `json:"spotStep"`
	PerpTick         float64            `json:"perpTick"`
	SpotTick         float64            `json:"spotTick"`
	PerpMin          float64            `json:"perpMin"`
	SpotMin          float64            `json:"spotMin"`
	PerpMinQty       float64            `json:"perpMinQty"`
	SpotMinQty       float64            `json:"spotMinQty"`
	PerpEquity       float64            `json:"perpEquity"`
	MarginEquity     float64            `json:"marginEquity"`
	DebtPrincipal    float64            `json:"debtPrincipal"`
	OtherOrderCount  int                `json:"otherOrderCount"`
	OtherPositions   map[string]float64 `json:"otherPositions,omitempty"`
	OtherDebts       map[string]float64 `json:"otherDebts,omitempty"`
	AvailablePerp    float64            `json:"availablePerp"`
	AvailableMargin  float64            `json:"availableMargin"`
	Borrowable       float64            `json:"borrowable"`
	Debt             float64            `json:"debt"`
	FreeBase         float64            `json:"freeBase"`
	PerpQty          float64            `json:"perpQty"`
	MarginLevel      float64            `json:"marginLevel"`
	LiquidationPrice float64            `json:"liquidationPrice"`
	PerpMaxQty       float64            `json:"perpMaxQty"`
	SpotMaxQty       float64            `json:"spotMaxQty"`
	BorrowStep       float64            `json:"borrowStep"`
	RepayStep        float64            `json:"repayStep"`
	BorrowMin        float64            `json:"borrowMin"`
	RepayMin         float64            `json:"repayMin"`
	NextHourlyRate   *float64           `json:"nextHourlyRate,omitempty"`
	PerpTakerRate    *float64           `json:"perpTakerRate,omitempty"`
	PerpOpenOrders   int                `json:"perpOpenOrders"`
	MarginOpenOrders int                `json:"marginOpenOrders"`
	BorrowIssue      string             `json:"borrowIssue,omitempty"`
}

type Venue interface {
	Inspect(context.Context, string) (Snapshot, error)
	Submit(context.Context, Request) (Result, error)
	Query(context.Context, Request) (Result, error)
}
