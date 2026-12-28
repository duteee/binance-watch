// Package trading coordinates orders across markets within one execution environment.
package trading

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/orderreport"
)

const (
	Paper = "paper"
	Demo  = "demo"
	Live  = "live"
)

type route struct{ host, prefix, order string }

var production = map[string]route{
	"spot":    {"api.binance.com", "/api/v3", "/api/v3/order"},
	"margin":  {"api.binance.com", "/api/v3", "/sapi/v1/margin/order"},
	"futures": {"fapi.binance.com", "/fapi/v1", "/fapi/v1/order"},
	"coinm":   {"dapi.binance.com", "/dapi/v1", "/dapi/v1/order"},
	"options": {"eapi.binance.com", "/eapi/v1", "/eapi/v1/order"},
	"convert": {"api.binance.com", "/sapi/v1/convert", ""},
}
var demoHosts = map[string]string{
	"spot": "demo-api.binance.com", "futures": "demo-fapi.binance.com",
	"coinm": "demo-dapi.binance.com", "options": "testnet.binancefuture.com",
}

// Include every signed route available to a restored/background account.
func LivePrivateHosts(portfolio bool) []string {
	x := exchange{portfolio: portfolio}
	hosts := make(map[string]struct{})
	for market, r := range production {
		if x.usesPM(market) {
			r.host = portfolioHost
		}
		hosts[r.host] = struct{}{}
	}
	return slices.Sorted(maps.Keys(hosts))
}

type exchange struct {
	portfolio         bool
	pm                PortfolioRisk
	mode, key, secret string
	public, private   *http.Client
	mu                sync.Mutex
	rules             map[string]ruleCache
	cooldown          time.Time
}

func newExchange(c config.Config) (*exchange, error) {
	return exchangeWithKeys(c, "", "")
}

// Custom profiles never mutate process-global environment variables. An empty
// pair is reserved for the original environment-backed default profile.
func exchangeWithKeys(c config.Config, key, secret string) (*exchange, error) {
	mode := c.Execution.Mode
	x := &exchange{mode: mode, rules: map[string]ruleCache{}, portfolio: c.Binance.PortfolioMargin}
	if (key == "") != (secret == "") || mode == Paper && key != "" {
		return nil, errors.New("账户凭据与交易环境不匹配")
	}
	x.key, x.secret = key, secret
	if x.portfolio && mode == Demo {
		return nil, errors.New("组合保证金没有已确认的官方模拟通道")
	}
	switch mode {
	case Paper:
	case Demo:
		if key == "" {
			x.key, x.secret = os.Getenv("BINANCE_DEMO_API_KEY"), os.Getenv("BINANCE_DEMO_API_SECRET")
		}
		if x.key != "" && (x.key == os.Getenv(c.Binance.APIKeyEnv) || x.secret == os.Getenv(c.Binance.APISecretEnv)) {
			return nil, errors.New("官方模拟与实盘必须使用不同的密钥")
		}
	case Live:
		if !c.Binance.LiveTrading || !c.Binance.MultiMarket {
			return nil, errors.New("未授权多市场实盘")
		}
		if key == "" {
			x.key, x.secret = os.Getenv(c.Binance.APIKeyEnv), os.Getenv(c.Binance.APISecretEnv)
		}
		if x.key != "" && (x.key == os.Getenv("BINANCE_DEMO_API_KEY") || x.secret != "" && x.secret == os.Getenv("BINANCE_DEMO_API_SECRET")) {
			return nil, errors.New("实盘不能使用模拟密钥")
		}
	default:
		return nil, errors.New("无效交易环境")
	}
	if mode != Live && c.Binance.LiveTrading {
		return nil, errors.New("模拟环境要求 liveTrading=false")
	}
	if mode != Paper && (x.key == "" || x.secret == "" || !signedPermissions(c).Controlled) {
		return nil, errors.New("请先设置控制口令，并在账户管理中添加对应环境的交易密钥")
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	policy := c.Network()
	if err := policy.Validate(mode == Live); err != nil {
		return nil, err
	}
	if mode == Live {
		if err := policy.CheckPrivate(LivePrivateHosts(x.portfolio)...); err != nil {
			return nil, err
		}
	}
	x.private = &http.Client{Transport: policy.Transport(mode == Live), Timeout: 8 * time.Second, CheckRedirect: noRedirect}
	x.public = &http.Client{Transport: policy.Transport(false), Timeout: 8 * time.Second, CheckRedirect: noRedirect}
	return x, nil
}
func (x *exchange) route(u string) (route, error) {
	r, ok := production[u]
	if !ok {
		return r, errors.New("未知交易品种")
	}
	if x.mode == Demo {
		r.host = demoHosts[u]
		if r.host == "" {
			return route{}, fmt.Errorf("%s 暂无已确认的官方模拟接口，请选择本地模拟", u)
		}
	}
	return r, nil
}

type exchangeError struct{ status, code int }

var errCooling = errors.New("币安限流中，未发送请求")

func (e exchangeError) Error() string {
	return fmt.Sprintf("币安 HTTP %d（错误码 %d）", e.status, e.code)
}
func rejected(err error) bool {
	var e exchangeError
	return errors.Is(err, errCooling) || errors.As(err, &e) && orderreport.DefinitiveRejection(e.status, e.code)
}

// Private destinations never come from the browser, feed overrides, proxies or redirects.
func (x *exchange) call(ctx context.Context, u, method, path string, p url.Values, signed bool, dst any) error {
	return x.request(ctx, u, method, path, p, signed, nil, dst)
}
func (x *exchange) request(ctx context.Context, u, method, path string, p url.Values, signed bool, data []byte, dst any) error {
	r, err := x.route(u)
	if err != nil {
		return err
	}
	if !signed && method != "GET" {
		return errors.New("公开接口只允许读取行情")
	}
	x.mu.Lock()
	cooling := time.Now().Before(x.cooldown)
	x.mu.Unlock()
	if cooling {
		return errCooling
	}
	if p == nil {
		p = url.Values{}
	}
	client := x.public
	payload := p.Encode()
	c2c := strings.HasPrefix(path, "/sapi/v1/c2c/")
	if c2c && (!signed || u != "spot" || x.mode != Live) {
		return errors.New("当前环境禁止访问 P2P 实盘")
	}
	if signed {
		if x.usesPM(u) {
			if x.mode != Live || !strings.HasPrefix(path, "/papi/v1/") {
				return errors.New("组合保证金通道路由不匹配")
			}
			r.host = portfolioHost
		} else if strings.HasPrefix(path, "/papi/") {
			return errors.New("组合保证金未启用")
		}
		if (x.mode != Live && x.mode != Demo) || x.key == "" || x.secret == "" {
			return errors.New("当前环境禁止签名请求")
		}
		client = x.private
		ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
		if c2c {
			if payload != "" {
				payload += "&"
			}
			payload += "recvWindow=5000&timestamp=" + ts
		} else {
			p.Set("timestamp", ts)
			p.Set("recvWindow", "5000")
			payload = p.Encode()
		}
		mac := hmac.New(sha256.New, []byte(x.secret))
		mac.Write([]byte(payload))
		payload += "&signature=" + hex.EncodeToString(mac.Sum(nil))
	} else if x.mode == Paper && (u == "spot" || u == "margin") {
		r.host = "data-api.binance.vision"
	}
	dest := "https://" + r.host + path
	var body io.Reader
	if c2c {
		dest += "?" + payload
		if method == "POST" {
			body = strings.NewReader(string(data))
		}
	} else if method == "POST" {
		body = strings.NewReader(payload)
	} else if len(p) > 0 {
		dest += "?" + payload
	}
	req, err := http.NewRequestWithContext(ctx, method, dest, body)
	if err != nil {
		return errors.New("币安请求构建失败")
	}
	if signed {
		req.Header.Set("X-MBX-APIKEY", x.key)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if c2c {
		req.Header.Set("User-Agent", "binance-wallet/1.0.0 (Skill) binance-trader/1.0")
		if method == "POST" {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s 请求未确认", u, path)
	}
	defer res.Body.Close()
	if res.StatusCode == 429 || res.StatusCode == 418 {
		sec, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		if sec < 1 {
			sec = 60
		}
		x.mu.Lock()
		x.cooldown = time.Now().Add(time.Duration(sec) * time.Second)
		x.mu.Unlock()
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return errors.New("交易所回报读取失败")
	}
	if res.StatusCode/100 != 2 {
		var e struct{ Code int }
		_ = json.Unmarshal(raw, &e)
		return exchangeError{res.StatusCode, e.Code}
	}
	if string(raw) == "null" || json.Unmarshal(raw, dst) != nil {
		return errors.New("交易所回报格式无效")
	}
	return nil
}
func (x *exchange) get(ctx context.Context, u, path string, p url.Values, dst any) error {
	return x.call(ctx, u, "GET", path, p, true, dst)
}
func num(n float64) string            { return strconv.FormatFloat(n, 'f', -1, 64) }
func number(n json.Number) float64    { f, _ := n.Float64(); return f }
func params(symbol string) url.Values { return url.Values{"symbol": {symbol}} }
func futures(u string) bool           { return u == "coinm" || u == "futures" }
