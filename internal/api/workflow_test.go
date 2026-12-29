package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func TestWorkflowDraftMatchesSavedReplay(t *testing.T) {
	srv, defs := editorFixture(t)
	raw, err := os.ReadFile("../../docs/examples/permanent-reversal.json")
	if err != nil {
		t.Fatal(err)
	}
	call := func(path string, body []byte, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Echo().ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s status %d %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	check := func(data []byte, want bool) {
		t.Helper()
		var v struct{ OK bool }
		out := call("/api/strategies/validate", data, 200)
		if json.Unmarshal(out, &v) != nil || v.OK != want {
			t.Fatal(string(out))
		}
	}
	check(raw, true)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	check(bytes.Replace(raw, fields["activation"], []byte("null"), 1), false)
	delete(fields, "activation")
	withoutActivation, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	check(withoutActivation, true)
	for _, pair := range [][2]string{
		{`"firstSide": "LONG"`, `"firstSide": null`},
		{`"firstSide": "LONG"`, `"firstSide": ""`},
		{`"entrySide": "NONE"`, `"entrySide": null`},
		{`"firstSide": "LONG"`, `"firstside": "LONG"`},
		{`"permanent": true`, `"permanent": true,"holdBars": 48`},
		{`"ruleId": "death"`, `"ruleId": "golden"`},
	} {
		bad := bytes.Replace(raw, []byte(pair[0]), []byte(pair[1]), 1)
		if bytes.Equal(raw, bad) {
			t.Fatal("example changed", pair)
		}
		check(bad, false)
		call("/api/strategies", bad, 400)
	}
	const start int64 = 1704067200
	bars := make([]model.Candle, 95)
	price := 100.
	for i := range bars {
		open := price
		if i == 24 {
			price = 120
		}
		if i == 80 {
			price = 110
		}
		bars[i] = model.Candle{TS: start + int64(i)*300, Open: open, High: max(price, open), Low: min(price, open), Close: price, Vol: 10}
	}
	srv.SetKlinesFetcher(rangeKlinesStub{candles: bars})
	run := func(saved bool) strategyx.BacktestResult {
		t.Helper()
		request := map[string]any{"symbol": "BTCUSDT", "interval": "5m", "capital": 1000, "startTime": start, "endTime": bars[len(bars)-1].TS}
		if saved {
			request["strategyId"] = "permanent-reversal"
		} else {
			request["strategy"] = json.RawMessage(raw)
		}
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		var out strategyx.BacktestResult
		if err := json.Unmarshal(call("/api/backtests", body, 200), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	preview := run(false)
	if len(preview.Trades) != 2 || len(preview.WorkflowTrace) != 4 || preview.WorkflowTrace[3].To != "等待金叉" {
		t.Fatal(preview.WorkflowTrace, preview.Warnings)
	}
	call("/api/strategies", raw, 201)
	d, err := defs.Get("permanent-reversal")
	if err != nil || d.Enabled || !d.Activation.Permanent || d.Activation.FirstSide != "LONG" || d.Workflow == nil {
		t.Fatal(d, err)
	}
	saved := run(true)
	if !reflect.DeepEqual(saved.WorkflowTrace, preview.WorkflowTrace) || !reflect.DeepEqual(saved.Trades, preview.Trades) {
		t.Fatal("draft and saved strategies diverge")
	}
}
