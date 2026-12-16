package hedge

// Historical fields are decoded for audit and recovery of version 1 journals.
// They are never turned into new decisions. The legacy profile is only read
// from the command line and does not provide an entry policy.
type LedgerPolicy struct {
	Equity         float64 `json:"equity"`
	Strategies     string  `json:"strategies"`
	Mode           string  `json:"mode"`
	TicketPct      float64 `json:"ticketPct"`
	BudgetPct      float64 `json:"budgetPct"`
	StressPct      float64 `json:"stressPct"`
	GrossPct       float64 `json:"grossPct"`
	DailyLossPct   float64 `json:"dailyLossPct"`
	DrawdownPct    float64 `json:"drawdownPct"`
	KellyPct       float64 `json:"kellyPct"`
	Borrow         float64 `json:"borrow"`
	Depth          float64 `json:"depth"`
	Margin         float64 `json:"margin"`
	Step           float64 `json:"step"`
	MinOrder       float64 `json:"minOrder"`
	Slots          int     `json:"slots"`
	ExtraBps       float64 `json:"extraBps"`
	BorrowDailyPct float64 `json:"borrowDailyPct"`
}

type EntryRecord struct {
	PerpClose float64  `json:"perpClose"`
	SpotClose float64  `json:"spotClose,omitempty"`
	Symbol    string   `json:"symbol"`
	TS        int64    `json:"ts"`
	Alert     string   `json:"alert,omitempty"`
	Strategy  string   `json:"strategy,omitempty"`
	Reason    string   `json:"reason"`
	Basis     float64  `json:"basis"`
	Median    float64  `json:"median"`
	Funding   *float64 `json:"funding,omitempty"`
	Up        float64  `json:"up"`
	Change    float64  `json:"change"`
	Span      float64  `json:"span"`
	Ratio     float64  `json:"ratio"`
	SpotHour  float64  `json:"spotHour"`
	PerpHour  float64  `json:"perpHour"`
	Paired    bool     `json:"paired"`
}

type Cap struct {
	Name   string  `json:"name"`
	Amount float64 `json:"amount"`
}
type Decision struct {
	EntryRecord
	Qty        float64 `json:"qty"`
	Caps       []Cap   `json:"caps"`
	Binding    string  `json:"binding"`
	Notional   float64 `json:"notional"`
	Gross      float64 `json:"gross"`
	StressLoss float64 `json:"stressLoss"`
	Rejected   string  `json:"rejected,omitempty"`
}

// Only existing positions retain the exit conditions they had when opened.
func (c EntryRecord) Deadline() int64 {
	if c.Strategy == "F" {
		return c.TS + 8*3600
	}
	return c.TS + 4*3600
}
func (c EntryRecord) ExitSignal(ts int64, basis float64) string {
	if ts >= c.Deadline() {
		return "到期"
	}
	if c.Strategy == "E" {
		if basis >= c.Basis*.5 {
			return "折价收敛"
		}
		if basis <= c.Basis-.05 {
			return "折价扩大"
		}
	}
	return ""
}
