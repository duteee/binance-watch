// Package orderreport classifies Binance responses shared by single-market
// orders and legacy exits. Each caller verifies its own order identity first.
package orderreport

import (
	"math"
	"strconv"
)

// DefinitiveRejection is deliberately an allowlist. In particular -2010
// can indicate a duplicate identifier and requires lookup by the original ID.
func DefinitiveRejection(status, code int) bool {
	if status < 400 || status >= 500 || status == 408 || status == 429 || status == 418 {
		return false
	}
	switch code {
	case -1013, -1021, -1022, -1100, -1101, -1102, -1103, -1104, -1105, -1106, -1111, -1114, -1115, -1116, -1117, -1121, -1130,
		-2014, -2015, -2018, -2019, -2021, -2022, -2024, -2025, -2027, -3006, -3007, -3012, -3015, -3045, -4002, -4004, -4005, -4013, -4014, -4023, -4164:
		return true
	}
	return false
}

// ConsistentZero rejects evidence of a fill alongside a zero executed quantity.
// Some endpoints omit averages or quote amounts for unfilled orders.
func ConsistentZero(fillCount int, amounts ...string) bool {
	if fillCount != 0 {
		return false
	}
	for _, raw := range amounts {
		if raw == "" {
			continue
		}
		if n, err := strconv.ParseFloat(raw, 64); err != nil || n != 0 {
			return false
		}
	}
	return true
}

// TerminalQuantity checks status and quantity. Call ConsistentZero for zero fills.
// Expiry and cancellation can leave a real partial fill.
func TerminalQuantity(status, executed string, requested float64) (float64, bool) {
	q, err := strconv.ParseFloat(executed, 64)
	if err != nil || !(q >= 0 && q <= requested) || requested <= 0 || math.IsInf(requested, 0) {
		return 0, false
	}
	switch status {
	case "FILLED":
		return q, q == requested
	case "REJECTED":
		return q, q == 0
	case "EXPIRED", "CANCELED", "EXPIRED_IN_MATCH":
		return q, true
	default:
		return 0, false
	}
}
