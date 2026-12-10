package execution

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

// Broker 订单执行抽象：策略/风控只依赖本接口，不感知通道实现。
type Broker interface {
	Mode() string
	// MarketOrder 市价下单，返回成交价与成交量。side: BUY/SELL。
	MarketOrder(ctx context.Context, symbol, side string, qty, refPrice float64) (filledPx, filledQty float64, err error)
	// PlaceTPSL 成交后挂止盈止损（现货 OCO / 合约条件单）；未启用实盘时为空操作（本地监控兜底）。
	PlaceTPSL(ctx context.Context, pos model.Position) error
	BalanceUSDT(ctx context.Context) (float64, error)
}

// RoundDown 按数量步长 LOT_SIZE 向下取整。
func RoundDown(qty, step float64) float64 {
	if step <= 0 {
		return qty
	}
	return math.Floor(qty/step) * step
}

// RoundPrice 按价格步长 PRICE_FILTER 取整（默认向下）。
func RoundPrice(px, tick float64) float64 {
	if tick <= 0 {
		return px
	}
	return math.Floor(px/tick) * tick
}

// ---------- DisabledBroker（实盘未启用时的空通道：只拒单，不撮合） ----------

type DisabledBroker struct{}

func (b *DisabledBroker) Mode() string { return "off" }

func (b *DisabledBroker) BalanceUSDT(ctx context.Context) (float64, error) { return 0, nil }

func (b *DisabledBroker) PlaceTPSL(ctx context.Context, pos model.Position) error { return nil }

func (b *DisabledBroker) MarketOrder(ctx context.Context, symbol, side string, qty, refPrice float64) (float64, float64, error) {
	return 0, 0, fmt.Errorf("实盘未启用：需设置 liveTrading=true 并配置 BINANCE_API_KEY/BINANCE_API_SECRET 后重启")
}

// ---------- BinanceBroker（真实下单，默认禁用） ----------

type BinanceBroker struct {
	cfg     config.Config
	client  *http.Client
	apiKey  string
	secret  string
	enabled bool
}

func NewBinanceBroker(cfg config.Config) *BinanceBroker {
	key := os.Getenv(cfg.Binance.APIKeyEnv)
	sec := os.Getenv(cfg.Binance.APISecretEnv)
	b := &BinanceBroker{cfg: cfg, client: &http.Client{Timeout: 15 * time.Second}, apiKey: key, secret: sec}
	// 安全硬约束：未显式开启 liveTrading 或缺密钥时拒绝一切真实下单。
	b.enabled = cfg.Binance.LiveTrading && key != "" && sec != "" && cfg.Execution.Mode == "live"
	return b
}

func (b *BinanceBroker) Mode() string  { return "live" }
func (b *BinanceBroker) Enabled() bool { return b.enabled }

func (b *BinanceBroker) sign(params url.Values) string {
	mac := hmac.New(sha256.New, []byte(b.secret))
	mac.Write([]byte(params.Encode()))
	return hex.EncodeToString(mac.Sum(nil))
}

func (b *BinanceBroker) signedPost(ctx context.Context, path string, params url.Values) ([]byte, error) {
	if !b.enabled {
		return nil, fmt.Errorf("live trading disabled: need BINANCE_API_KEY/SECRET + liveTrading=true + mode=live")
	}
	params.Set("timestamp", strconv.FormatInt(time.Now().UnixMilli(), 10))
	params.Set("signature", b.sign(params))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(b.cfg.Binance.APIBase, "/")+path, strings.NewReader(params.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-MBX-APIKEY", b.apiKey)
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("binance %s -> %d %s", path, resp.StatusCode, trunc(string(body), 400))
	}
	return body, nil
}

func (b *BinanceBroker) signedGet(ctx context.Context, path string, params url.Values) ([]byte, error) {
	if !b.enabled {
		return nil, fmt.Errorf("live trading disabled")
	}
	params.Set("timestamp", strconv.FormatInt(time.Now().UnixMilli(), 10))
	params.Set("signature", b.sign(params))
	u := strings.TrimRight(b.cfg.Binance.APIBase, "/") + path + "?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-MBX-APIKEY", b.apiKey)
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("binance %s -> %d %s", path, resp.StatusCode, trunc(string(body), 400))
	}
	return body, nil
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func qtyStr(q float64) string {
	return strconv.FormatFloat(q, 'f', -1, 64)
}

type orderResp struct {
	OrderID     int64  `json:"orderId"`
	Symbol      string `json:"symbol"`
	Status      string `json:"status"`
	ExecutedQty string `json:"executedQty"`
	AvgPrice    string `json:"avgPrice"`
	CumQuote    string `json:"cumQuote,omitempty"`
}

func parseFF(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }

func (b *BinanceBroker) MarketOrder(ctx context.Context, symbol, side string, qty, refPrice float64) (float64, float64, error) {
	if !b.enabled {
		return 0, 0, fmt.Errorf("live trading disabled")
	}
	p := url.Values{}
	p.Set("symbol", symbol)
	p.Set("side", side)
	p.Set("type", "MARKET")
	p.Set("quantity", qtyStr(qty))
	path := "/api/v3/order"
	if b.cfg.Market.Universe == "futures" {
		path = "/fapi/v1/order"
	}
	body, err := b.signedPost(ctx, path, p)
	if err != nil {
		return 0, 0, err
	}
	var r orderResp
	if err := json.Unmarshal(body, &r); err != nil {
		return 0, 0, err
	}
	px := parseFF(r.AvgPrice)
	fq := parseFF(r.ExecutedQty)
	if px <= 0 && fq > 0 && r.CumQuote != "" {
		px = parseFF(r.CumQuote) / fq
	}
	if fq <= 0 {
		return 0, 0, fmt.Errorf("order not filled: status=%s", r.Status)
	}
	slog.Info("live order filled", "symbol", symbol, "side", side, "qty", fq, "price", px, "orderId", r.OrderID)
	return px, fq, nil
}

// PlaceTPSL 现货挂 OCO，合约挂两张条件单；失败仅日志（本地监控始终兜底）。
func (b *BinanceBroker) PlaceTPSL(ctx context.Context, pos model.Position) error {
	if !b.enabled {
		return nil
	}
	qty := qtyStr(pos.Qty)
	if b.cfg.Market.Universe == "spot" {
		// 现货多头 OCO：同一数量同时挂止盈限价与止损触发。
		p := url.Values{}
		p.Set("symbol", pos.Symbol)
		p.Set("side", "SELL")
		p.Set("quantity", qty)
		p.Set("price", strconv.FormatFloat(pos.TPPrice, 'f', -1, 64))
		p.Set("stopPrice", strconv.FormatFloat(pos.SLPrice, 'f', -1, 64))
		p.Set("stopLimitPrice", strconv.FormatFloat(pos.SLPrice*0.99, 'f', -1, 64))
		p.Set("stopLimitTimeInForce", "GTC")
		_, err := b.signedPost(ctx, "/api/v3/orderList/oco", p)
		if err != nil {
			slog.Warn("OCO placement failed (local TP/SL monitor remains active)", "symbol", pos.Symbol, "err", err)
		}
		return err
	}
	// U 本位合约：止盈/止损条件单 reduceOnly。
	for _, o := range []struct {
		typ string
		px  float64
	}{
		{"TAKE_PROFIT_MARKET", pos.TPPrice},
		{"STOP_MARKET", pos.SLPrice},
	} {
		p := url.Values{}
		p.Set("symbol", pos.Symbol)
		p.Set("side", map[bool]string{true: "SELL", false: "BUY"}[pos.Side == "LONG"])
		p.Set("type", o.typ)
		p.Set("quantity", qty)
		p.Set("stopPrice", strconv.FormatFloat(o.px, 'f', -1, 64))
		p.Set("reduceOnly", "true")
		if _, err := b.signedPost(ctx, "/fapi/v1/order", p); err != nil {
			slog.Warn("futures TP/SL placement failed", "symbol", pos.Symbol, "type", o.typ, "err", err)
		}
	}
	return nil
}

func (b *BinanceBroker) BalanceUSDT(ctx context.Context) (float64, error) {
	if !b.enabled {
		return 0, nil
	}
	if b.cfg.Market.Universe == "spot" {
		body, err := b.signedGet(ctx, "/api/v3/account", url.Values{})
		if err != nil {
			return 0, err
		}
		var acc struct {
			Balances []struct {
				Asset  string `json:"asset"`
				Free   string `json:"free"`
				Locked string `json:"locked"`
			} `json:"balances"`
		}
		if err := json.Unmarshal(body, &acc); err != nil {
			return 0, err
		}
		for _, bal := range acc.Balances {
			if bal.Asset == "USDT" {
				return parseFF(bal.Free), nil
			}
		}
		return 0, nil
	}
	body, err := b.signedGet(ctx, "/fapi/v2/account", url.Values{})
	if err != nil {
		return 0, err
	}
	var acc struct {
		TotalWalletBalance string `json:"totalWalletBalance"`
	}
	if err := json.Unmarshal(body, &acc); err != nil {
		return 0, err
	}
	return parseFF(acc.TotalWalletBalance), nil
}
