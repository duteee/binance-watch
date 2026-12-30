package model

import "math"

func validPrice(v float64) bool { return v > 0 && !math.IsInf(v, 0) }

// ObservePrice records an independent quote or subsequent fill. A position
// opened and closed without a sample has no observed range, even at breakeven.
func (p *Position) ObservePrice(price float64) {
	if !validPrice(price) {
		return
	}
	p.ObservedHigh = max(p.ObservedHigh, price)
	if p.ObservedLow == 0 || price < p.ObservedLow {
		p.ObservedLow = price
	}
}

// ExcursionRange includes earlier prices on scaled positions and restored
// ledgers. The two risk extrema alone are both seeded with the opening fill.
func (p Position) ExcursionRange() (high, low float64) {
	if validPrice(p.HighestPrice) && validPrice(p.LowestPrice) && p.HighestPrice > p.LowestPrice {
		p.ObservePrice(p.HighestPrice)
		p.ObservePrice(p.LowestPrice)
	}
	return p.ObservedHigh, p.ObservedLow
}

// SetExcursions measures price movement from the entry average for this exit
// leg. Pass (0, 0) when only the two endpoints are known.
func (t *TradeRecord) SetExcursions(high, low float64) {
	t.MfePct, t.MaePct, t.ExcursionSource = 0, 0, ""
	entry, exit := t.EntryPrice, t.ExitPrice
	expired := exit == 0 && t.Universe == "options" && t.ExitReason == "到期归零"
	if !validPrice(entry) || !validPrice(exit) && !expired || t.Side != "LONG" && t.Side != "SHORT" {
		return
	}
	hi, lo := max(entry, exit), min(entry, exit)
	source := "endpoints"
	if validPrice(high) && validPrice(low) && high >= low {
		hi, lo = max(hi, high), min(lo, low)
		source = "tracked"
	}
	var gain, loss float64
	if t.Side == "SHORT" {
		gain, loss = (entry-lo)/entry*100, (entry-hi)/entry*100
	} else {
		gain, loss = (hi-entry)/entry*100, (lo-entry)/entry*100
	}
	if math.IsInf(gain, 0) || math.IsInf(loss, 0) {
		return
	}
	t.MfePct, t.MaePct, t.ExcursionSource = gain, loss, source
}
