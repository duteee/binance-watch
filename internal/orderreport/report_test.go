package orderreport

import "testing"

func TestTerminalQuantity(t *testing.T) {
	for _, tc := range []struct {
		status, qty string
		want        float64
		known       bool
	}{
		{"EXPIRED", "4", 4, true}, {"CANCELED", "0", 0, true}, {"FILLED", "10", 10, true},
		{"REJECTED", "0", 0, true}, {"REJECTED", "1", 0, false}, {"FILLED", "0", 0, false},
		{"FILLED", "9", 0, false}, {"EXPIRED", "11", 0, false}, {"CANCELED", "NaN", 0, false},
		{"EXPIRED", "", 0, false}, {"PARTIALLY_FILLED", "3", 0, false}, {"NEW", "0", 0, false},
	} {
		q, ok := TerminalQuantity(tc.status, tc.qty, 10)
		if ok != tc.known || ok && q != tc.want {
			t.Errorf("%+v got %v,%v", tc, q, ok)
		}
	}
}

func TestRejectionRequiresKnownCodeAndStatus(t *testing.T) {
	for _, tc := range []struct {
		status, code int
		want         bool
	}{
		{400, -2019, true}, {400, -2010, false}, {408, -2019, false}, {429, -2019, false}, {503, -2019, false}, {400, 0, false},
	} {
		if DefinitiveRejection(tc.status, tc.code) != tc.want {
			t.Error(tc)
		}
	}
}
