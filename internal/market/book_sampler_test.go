package market

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"binance-trader/internal/config"
)

type sampleTransport func(*http.Request) *http.Response

func (fn sampleTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r), nil
}

func TestBookSamplerRetryAfterSurvivesFeedReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, policy, _ := sampleRadar(t)
		e.SetDisplayBooks(policy, map[string]bool{"ETHUSDT": true})
		var sampler BookSampler
		var primary, other, prices int
		transport := sampleTransport(func(r *http.Request) *http.Response {
			res := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[]"))}
			switch {
			case r.URL.Path == "/fapi/v2/ticker/price":
				prices++
			case r.URL.Path != bookSnapshotPath:
				t.Fatalf("unexpected request %s", r.URL)
			case r.URL.Host == "primary.invalid":
				primary++
				if primary == 1 {
					res.StatusCode = http.StatusTooManyRequests
					res.Header.Set("Retry-After", "30")
				}
			default:
				other++
			}
			return res
		})
		run := func(base string) *BinanceFeed {
			cfg := config.Default()
			cfg.Market.Universe, cfg.Binance.APIBase = "futures", base
			f := NewBinanceFeed(cfg)
			f.http.Transport = transport
			ctx, cancel := context.WithTimeout(t.Context(), 750*time.Millisecond)
			defer cancel()
			sampler.Run(ctx, f, e, func(cb func()) { cb() })
			return f
		}
		run("https://primary.invalid")
		restarted := run("https://primary.invalid/")
		restarted.PollPricesOnce(t.Context(), nil, nil)
		run("https://other.invalid")
		run("https://primary.invalid")
		if primary != 1 || other != 1 || prices != 1 {
			t.Fatalf("during backoff: primary=%d other=%d prices=%d", primary, other, prices)
		}
		time.Sleep(30 * time.Second)
		run("https://primary.invalid")
		if primary != 2 {
			t.Fatalf("after backoff: primary=%d", primary)
		}
	})
}

func TestPairExitPublicHistoryUsesSharedTrafficMeter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		closePrice := "100"
		switch r.URL.Path {
		case "/fapi/v1/klines":
			closePrice = "101"
		case "/api/v3/klines":
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
		fmt.Fprintf(w, `[[300000,"100","101","99","%s","4"]]`, closePrice)
	}))
	defer server.Close()
	meter := NewTrafficMeter()
	h := NewPairHistory(config.Default().Network(), meter)
	for _, f := range []*BinanceFeed{h.spot, h.futures} {
		cfg := f.getCfg()
		cfg.Binance.APIBase = server.URL
		f.SetConfig(cfg)
		defer f.http.CloseIdleConnections()
	}
	if basis, err := h.ClosedBasis(t.Context(), "BTCUSDT", 600); err != nil || basis <= 0 {
		t.Fatal(basis, err)
	}
	got := meter.Snapshot()
	if got.RESTRequests != (RESTRequests{History: 2}) || len(got.Sources) != 1 || got.Sources[0].Source != "rest" ||
		got.RxMinute == 0 || got.TxMinute == 0 || got.Connections != 2 {
		t.Fatalf("missing pair history traffic: %+v", got)
	}
}
