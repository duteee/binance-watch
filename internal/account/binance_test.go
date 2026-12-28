package account

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"binance-trader/internal/network"
)

const demoKey = "local-only-key"
const demoSecret = "local-only-secret"
const demoListenKey = "test-listen-key"
const cfgJSON = `{"dualSidePosition":false,"multiAssetsMargin":false,"canTrade":true}`
const accountJSON = `{"totalWalletBalance":"1200","totalMarginBalance":"1400","totalInitialMargin":"21","totalMaintMargin":"2","availableBalance":"1300","assets":[{"asset":"USDT","walletBalance":"950","marginBalance":"1000","initialMargin":"210","maintMargin":"12","availableBalance":"740"}],"positions":[{"symbol":"BTCUSDT","positionAmt":"-1.00","positionSide":"BOTH"}]}`
const positionsJSON = `[{"symbol":"BTCUSDT","positionAmt":"-1","entryPrice":"150","markPrice":"100","liquidationPrice":"126","positionSide":"BOTH","unRealizedProfit":"50"}]`

func loopConfig(t *testing.T, srv *httptest.Server) Config {
	t.Helper()
	return Config{APIBase: srv.URL, WSBase: "ws" + strings.TrimPrefix(srv.URL, "http") + "/private", APIKey: demoKey, Secret: demoSecret, Dir: t.TempDir()}
}

func TestUserStreamUsesPrivateProxyForLeaseAndReconnect(t *testing.T) {
	t.Setenv("BT_PROXY_SCOPE", "all")
	t.Setenv("no_proxy", "corp.example")
	hits := make(chan string, 4)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || strings.Contains(r.RequestURI, demoListenKey) || r.Header.Get("X-MBX-APIKEY") != "" {
			t.Error("unexpected request or exposed private credentials")
		}
		hits <- r.Host
		http.Error(w, "no tunnel", 403)
	}))
	defer proxy.Close()
	env := network.ReadEnvironment()
	cfg := Config{APIKey: demoKey, Secret: demoSecret, Network: env.Resolve(proxy.URL, nil)}
	b, err := newBinance(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// Only the local proxy receives these CONNECT requests.
	b.rest = "https://account.invalid"
	if _, err := b.lease(ctx, http.MethodPut); err == nil || len(hits) != 1 || <-hits != "account.invalid:443" {
		t.Fatal("listen key renewal did not use the proxy")
	}
	lease := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"listenKey":"%s"}`, demoListenKey)
	}))
	defer lease.Close()
	b.rest, b.client, b.ws = lease.URL, lease.Client(), "wss://stream.invalid/private/ws/"
	for range 2 {
		if _, err := b.Subscribe(ctx); err == nil || strings.Contains(err.Error(), demoListenKey) || len(hits) != 1 || <-hits != "stream.invalid:443" {
			t.Fatal("private WebSocket did not use the proxy, or exposed listenKey")
		}
	}
	cfg.Network = env.Resolve(proxy.URL, []string{streamHost})
	if _, err := newBinance(cfg); err == nil {
		t.Fatal("accepted direct route for private stream")
	}
}

func TestSignedSnapshotAndReadOnlyStream(t *testing.T) {
	var created, renewed, acks atomic.Int32
	var tradeTime atomic.Int64
	tradeTime.Store(time.Now().Add(-time.Minute).UnixMilli())
	// The server exposes only read-only data and user stream lease operations.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/private/ws/" + demoListenKey:
			if r.Header.Get("X-MBX-APIKEY") != "" {
				t.Error("key sent in stream request")
			}
			c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			_ = c.WriteMessage(websocket.TextMessage, fillJSON(6, tradeTime.Load()))
			for {
				if _, _, err = c.ReadMessage(); err != nil {
					return
				}
			}
		case "/fapi/v1/listenKey":
			if r.Header.Get("X-MBX-APIKEY") != demoKey || r.URL.RawQuery != "" {
				t.Error("unexpected lease authentication")
			}
			switch r.Method {
			case "POST":
				created.Add(1)
			case "PUT":
				renewed.Add(1)
			default:
				t.Error("unexpected lease method", r.Method)
			}
			fmt.Fprintf(w, `{"listenKey":%q}`, demoListenKey)
			return
		}
		if r.Method != "GET" || r.Header.Get("X-MBX-APIKEY") != demoKey {
			t.Error("unexpected account request")
		}
		raw, signature, ok := strings.Cut(r.URL.RawQuery, "&signature=")
		mac := hmac.New(sha256.New, []byte(demoSecret))
		mac.Write([]byte(raw))
		if !ok || signature != hex.EncodeToString(mac.Sum(nil)) || r.FormValue("timestamp") == "" {
			t.Error("incorrect HMAC")
		}
		switch r.URL.Path {
		case "/fapi/v1/accountConfig":
			io.WriteString(w, cfgJSON)
		case "/fapi/v3/account":
			io.WriteString(w, accountJSON)
		case "/fapi/v3/positionRisk":
			io.WriteString(w, positionsJSON)
		case "/fapi/v1/income":
			fmt.Fprintf(w, `[{"symbol":"BTCUSDT","asset":"BNB","incomeType":"COMMISSION","income":"-0.012","tranId":12,"tradeId":"6","time":%d},{"symbol":"BTCUSDT","asset":"USDT","incomeType":"FUNDING_FEE","income":"3.25","tranId":72,"tradeId":"","time":%d}]`, tradeTime.Load(), tradeTime.Load())
		case "/fapi/v1/userTrades":
			if r.FormValue("symbol") != "BTCUSDT" || r.FormValue("limit") != "1000" {
				t.Error("incorrect histories")
			}
			acks.Add(1)
			fmt.Fprintf(w, `[{"symbol":"BTCUSDT","positionSide":"BOTH","side":"BUY","price":"100","qty":"0.25","commission":"0.012","commissionAsset":"BNB","realizedPnl":"0","id":6,"orderId":101,"time":%d}]`, tradeTime.Load())
		default:
			t.Error("unexpected endpoint", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	cfg := loopConfig(t, srv)
	cfg.Owns = func(symbol, cid string, id int64) bool { return symbol == "BTCUSDT" && id == 101 }
	m, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.renew, m.historyDelay, m.snapshotDelay, m.heartbeat = time.Millisecond*30, time.Millisecond*10, time.Millisecond*10, time.Millisecond*15
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	eventually(t, func() bool { return !m.Snapshot().Blocked && renewed.Load() > 0 })
	s := m.Snapshot()
	if s.Wallet != 950 || s.Equity != 1000 || s.Available != 740 || s.Gross != 100 || s.MarginPct != 21 || s.MaintenanceMargin != 12 || s.MinLiquidationPct != 26 || s.Positions[0].Side != "SHORT" {
		t.Error(s)
	}
	if s.Funding["USDT"] != 3.25 || s.Fees["BNB"] != .012 || len(m.Fills("BTCUSDT", 101)) != 1 || created.Load() != 1 || acks.Load() == 0 {
		t.Error(s)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("WS read blocked after cancellation")
	}
	raw, _ := os.ReadFile(m.journal.path)
	jsonView, _ := json.Marshal(s)
	for _, secret := range []string{demoKey, demoSecret, demoListenKey, "signature="} {
		if strings.Contains(string(raw), secret) || strings.Contains(string(jsonView), secret) {
			t.Fatal("secret leakage")
		}
	}
}

func TestUnsupportedOrMalformedSnapshots(t *testing.T) {
	for _, row := range []struct{ name, configuration, account, positions string }{
		{"hedge", strings.Replace(cfgJSON, "false", "true", 1), accountJSON, positionsJSON},
		{"multi", strings.Replace(cfgJSON, `"multiAssetsMargin":false`, `"multiAssetsMargin":true`, 1), accountJSON, positionsJSON},
		{"incomplete", `{}`, accountJSON, positionsJSON},
		{"missing USDT", cfgJSON, strings.Replace(accountJSON, `"USDT"`, `"USDC"`, 1), positionsJSON},
		{"omitted active position", cfgJSON, accountJSON, "[]"},
		{"invalid quote", cfgJSON, accountJSON, strings.Replace(positionsJSON, `"100"`, `"NaN"`, 1)},
		{"wrong side", cfgJSON, accountJSON, strings.Replace(positionsJSON, `"-1"`, `"1"`, 1)},
		{"null", cfgJSON, accountJSON, "null"},
	} {
		t.Run(row.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/fapi/v1/accountConfig":
					io.WriteString(w, row.configuration)
				case "/fapi/v3/account":
					io.WriteString(w, row.account)
				case "/fapi/v3/positionRisk":
					io.WriteString(w, row.positions)
				default:
					t.Error("unexpected endpoint")
				}
			}))
			defer srv.Close()
			client, err := newBinance(loopConfig(t, srv))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = client.Snapshot(context.Background()); err == nil {
				t.Fatal("unsupported account accepted")
			}
		})
	}
}

func TestRejectUntrustedOrRedirectedEndpoints(t *testing.T) {
	for _, cfg := range []Config{
		{APIBase: "http://untrusted.example", WSBase: "ws://untrusted.example"},
		{APIBase: "https://fapi.binance.com", WSBase: "wss://untrusted.example"},
		{APIBase: "https://fapi.binance.com", WSBase: "wss://fstream.binancefuture.com"},
		{APIBase: "https://fapi.binance.com?x=y", WSBase: "wss://fstream.binance.com"},
	} {
		cfg.APIKey = demoKey
		cfg.Secret = demoSecret
		if _, err := newBinance(cfg); err == nil {
			t.Fatal("untrusted endpoints allowed")
		}
	}
	var leaks atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			leaks.Add(1)
		}
		http.Redirect(w, r, "/other", http.StatusFound)
	}))
	cfg := loopConfig(t, srv)
	client, err := newBinance(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Snapshot(context.Background()); err == nil || leaks.Load() > 0 {
		t.Fatal("redirect followed")
	}
	srv.Close()
	if _, err = client.Snapshot(context.Background()); err == nil || strings.Contains(err.Error(), "signature=") {
		t.Fatal(err)
	}
}

func TestHistorySplitsSaturatedPages(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		start, _ := strconv.ParseInt(r.FormValue("startTime"), 10, 64)
		end, _ := strconv.ParseInt(r.FormValue("endTime"), 10, 64)
		if start < end || start == 3 {
			io.WriteString(w, "["+strings.Repeat("{},", 999)+"{}]")
		} else {
			fmt.Fprintf(w, `[{"incomeType":"FUNDING_FEE","asset":"USDT","income":"1","tranId":%d,"time":%d,"tradeId":""}]`, start, start)
		}
	}))
	defer srv.Close()
	client, err := newBinance(loopConfig(t, srv))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := client.Income(context.Background(), 1, 2)
	if err != nil || requests.Load() != 3 || len(rows) != 2 || rows[0].TransactionID != 1 || rows[1].TransactionID != 2 {
		t.Fatal(rows, err)
	}
	if _, err = client.Income(context.Background(), 3, 3); err == nil {
		t.Fatal("incomplete history was treated as complete")
	}
}
