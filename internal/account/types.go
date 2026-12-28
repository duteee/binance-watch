// Package account monitors a Binance USD-M one-way account. It never places,
// cancels, borrows, or transfers assets. Its only writes to Binance create and
// renew the user-data stream.
package account

import (
	"context"
	"time"

	"binance-trader/internal/network"
)

// Limits are in percentage points. Zero fields use 80%, 10%, 45s respectively.
type Limits struct {
	MaxMarginPct      float64 `json:"maxMarginPct"`
	MinLiquidationPct float64 `json:"minLiquidationPct"`
	MaxAgeSec         int     `json:"maxAgeSec"`
}

type Config struct {
	Network         network.Policy
	APIBase, WSBase string
	APIKey, Secret  string
	Dir             string
	Limits          Limits
	// Optional callbacks must be quick. No callback is invoked under the monitor lock.
	Symbols  func() []string
	Owns     func(symbol, clientID string, orderID int64) bool
	OnChange func()
	// Optional custom authenticated transport. Supply an opaque AccountID to
	// isolate local state in this case. No keys are needed for custom sources.
	Source    Source
	AccountID string
}

// Source models read-only signed requests and the lease for a user-data stream.
type Source interface {
	Snapshot(context.Context) (Balances, error)
	Trades(ctx context.Context, symbol string, startMS, endMS int64) ([]Event, error)
	Income(ctx context.Context, startMS, endMS int64) ([]Event, error)
	Subscribe(context.Context) (Stream, error)
}

type Stream interface {
	Read() ([]byte, error)
	Renew(context.Context) error
	Close() error // must unblock Read
}

type Position struct {
	Symbol           string  `json:"symbol"`
	Side             string  `json:"side"`
	Qty              float64 `json:"qty"`
	EntryPrice       float64 `json:"entryPrice"`
	MarkPrice        float64 `json:"markPrice"`
	LiquidationPrice float64 `json:"liquidationPrice"`
	LiquidationPct   float64 `json:"liquidationPct"`
	Unrealized       float64 `json:"unrealized"`
}

type Balances struct {
	AsOf              time.Time  `json:"asOf"`
	Equity            float64    `json:"equity"`
	Wallet            float64    `json:"wallet"`
	Available         float64    `json:"available"`
	InitialMargin     float64    `json:"initialMargin"`
	MaintenanceMargin float64    `json:"maintenanceMargin"`
	MarginPct         float64    `json:"marginPct"`
	Gross             float64    `json:"gross"`
	MinLiquidationPct float64    `json:"minLiquidationPct"`
	Positions         []Position `json:"positions"`
}

// Event values retain the settlement currency. Fee is positive for a cost,
// Amount is signed cash flow (funding income is positive). Order IDs are
// strings on the wire to preserve integer precision in JavaScript.
type Event struct {
	Kind          string    `json:"kind"`
	TS            time.Time `json:"ts"`
	Source        string    `json:"source"`
	Symbol        string    `json:"symbol,omitempty"`
	Side          string    `json:"side,omitempty"`
	ClientID      string    `json:"clientId,omitempty"`
	OrderID       int64     `json:"orderId,string,omitempty"`
	TradeID       int64     `json:"tradeId,string,omitempty"`
	TransactionID int64     `json:"transactionId,string,omitempty"`
	Qty           float64   `json:"qty,omitempty"`
	Price         float64   `json:"price,omitempty"`
	Realized      float64   `json:"realized,omitempty"`
	Fee           float64   `json:"fee,omitempty"`
	Asset         string    `json:"asset,omitempty"`
	Amount        float64   `json:"amount,omitempty"`
	External      bool      `json:"external,omitempty"`
	Reason        string    `json:"reason,omitempty"`
}

type Snapshot struct {
	Balances
	Limits      Limits             `json:"limits"`
	Blocked     bool               `json:"blocked"`
	Ready       bool               `json:"ready"`
	Connected   bool               `json:"connected"`
	Review      bool               `json:"review"`
	Reasons     []string           `json:"reasons"`
	LastEvent   time.Time          `json:"lastEvent"`
	LastHistory time.Time          `json:"lastHistory"`
	Since       time.Time          `json:"since"`
	Fees        map[string]float64 `json:"fees"`
	Funding     map[string]float64 `json:"funding"`
	Recent      []Event            `json:"recent"`
}
