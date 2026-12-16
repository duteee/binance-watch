package venue

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	marginHost  = "https://api.binance.com"
	futuresHost = "https://fapi.binance.com"
	freshFor    = 3 * time.Second
	maxBody     = 16 << 20
	debtPath    = "/sapi/v1/margin/borrow-repay"
)

var (
	symbolPattern      = regexp.MustCompile(`^[A-Z0-9]{1,24}USDT$`)
	clientPattern      = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,36}$`)
	transactionPattern = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	assetPattern       = regexp.MustCompile(`^[A-Z0-9]{1,24}$`)
	errMalformed       = errors.New("交易所响应字段缺失或无效")
)

type binance struct {
	apiKey, secret string
	client         *http.Client
	mu             sync.Mutex // serializes a session and its once-only preflight
	check          preflight
	batch          *accountReads
	markets        map[string]marketRules
	lastLoan       time.Time
	throttleMu     sync.Mutex
	pauseUntil     time.Time
}

type preflight struct {
	snap    Snapshot
	checked time.Time
	rules   marketRules
}

var _ Venue = (*binance)(nil)

// NewBinance performs no I/O. Only the two hard-coded HTTPS origins are used.
// A caller must explicitly supply the trading account's HMAC key pair.
func NewBinance(apiKey, secret string) (Venue, error) {
	if apiKey == "" || secret == "" || strings.TrimSpace(apiKey) != apiKey || strings.ContainsAny(apiKey, "\r\n") || strings.TrimSpace(secret) == "" {
		return nil, errors.New("缺少有效配对账户凭据")
	}
	return newClient(apiKey, secret, nil), nil
}

// The test transport maps the fixed production URLs to a local httptest server.
func newClient(key, secret string, transport http.RoundTripper) *binance {
	return &binance{apiKey: key, secret: secret,
		client: &http.Client{Transport: transport, Timeout: 8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		markets: map[string]marketRules{}}
}

func (b *binance) throttled() bool {
	b.throttleMu.Lock()
	defer b.throttleMu.Unlock()
	return time.Now().Before(b.pauseUntil)
}

func (b *binance) backoff(retry string) {
	sec, err := strconv.ParseInt(retry, 10, 32)
	if err != nil || sec <= 0 {
		sec = 60
	}
	resume := time.Now().Add(time.Duration(sec) * time.Second)
	b.throttleMu.Lock()
	defer b.throttleMu.Unlock()
	if resume.After(b.pauseUntil) {
		b.pauseUntil = resume
	}
}

// The exchange may accept an order even when the HTTP response is lost.
// Only well-defined validation or risk rejections are conclusive.
func definitiveRejection(status, code int) bool {
	if status < 400 || status >= 500 || status == 408 || status == 429 || status == 418 {
		return false
	}
	switch code {
	case -1013, -1021, -1022, -1100, -1101, -1102, -1103, -1104, -1105, -1106, -1111, -1114, -1115, -1116, -1117, -1121, -1130,
		-2014, -2015, -2018, -2019, -2021, -2022, -2024, -2025, -2027, -3006, -3007, -3012, -3015, -3045, -4002, -4004, -4005, -4013, -4014, -4023, -4164:
		return true
	}
	// In particular, -2010 might indicate a duplicate client identifier.
	return false
}

func (b *binance) get(ctx context.Context, path string, params url.Values, out any) error {
	return b.do(ctx, http.MethodGet, path, params, out)
}
func (b *binance) post(ctx context.Context, path string, params url.Values, out any) error {
	return b.do(ctx, http.MethodPost, path, params, out)
}

func (b *binance) do(ctx context.Context, method, path string, params url.Values, out any) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if b.throttled() {
		return errors.New("交易所限频，等待冷却")
	}
	host := marginHost
	if strings.HasPrefix(path, "/fapi/") {
		host = futuresHost
	}
	signed := true
	switch path {
	case "/api/v3/exchangeInfo", "/fapi/v1/exchangeInfo", "/api/v3/ticker/bookTicker", "/fapi/v1/ticker/bookTicker", "/sapi/v1/margin/allAssets", "/sapi/v1/margin/allPairs":
		signed = false
	}
	if params == nil {
		params = url.Values{}
	}
	if signed {
		params.Set("timestamp", strconv.FormatInt(time.Now().UnixMilli(), 10))
		params.Set("recvWindow", "5000")
	}
	encoded := params.Encode()
	if signed {
		mac := hmac.New(sha256.New, []byte(b.secret))
		mac.Write([]byte(encoded))
		encoded += "&signature=" + hex.EncodeToString(mac.Sum(nil))
	}
	endpoint := host + path
	var body io.Reader
	write := method == http.MethodPost
	if write {
		body = strings.NewReader(encoded)
	} else if encoded != "" {
		endpoint += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return errors.New("构建交易所请求失败")
	}
	if signed || strings.HasPrefix(path, "/sapi/") {
		req.Header.Set("X-MBX-APIKEY", b.apiKey)
	}
	if write {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	// Never forward raw transport errors, signed URLs or exchange messages.
	unconfirmed := func() error {
		if write {
			return ErrUnknown
		}
		return fmt.Errorf("读取 %s 失败", path)
	}
	response, err := b.client.Do(req)
	if err != nil {
		return unconfirmed()
	}
	defer response.Body.Close()
	if response.StatusCode == 429 || response.StatusCode == 418 {
		b.backoff(response.Header.Get("Retry-After"))
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return unconfirmed()
	}
	if response.StatusCode != http.StatusOK {
		var detail struct{ Code int }
		_ = json.Unmarshal(raw, &detail)
		if write && !definitiveRejection(response.StatusCode, detail.Code) {
			return ErrUnknown
		}
		return fmt.Errorf("%s 请求失败 (HTTP %d, code %d)", path, response.StatusCode, detail.Code)
	}
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" || json.Unmarshal(raw, out) != nil {
		return unconfirmed()
	}
	return nil
}

func validSymbol(symbol string) bool {
	return symbolPattern.MatchString(symbol) && symbol != "USDTUSDT"
}
func base(symbol string) string { return strings.TrimSuffix(symbol, "USDT") }
func num(x float64) string      { return strconv.FormatFloat(x, 'f', -1, 64) }
func finite(x float64) bool     { return !math.IsNaN(x) && !math.IsInf(x, 0) }
func positive(x float64) bool   { return x > 0 && finite(x) }
func parse(s string) (float64, error) {
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || !finite(n) {
		return 0, errMalformed
	}
	return n, nil
}
func nonnegative(s string) (float64, error) {
	n, err := parse(s)
	if err != nil || n < 0 {
		return 0, errMalformed
	}
	return n, nil
}
func signedFresh(ms int64) bool {
	diff := time.Since(time.UnixMilli(ms))
	return diff >= -time.Second && diff <= freshFor
}
func same(a, b float64) bool {
	return a == b || math.Abs(a-b) <= max(math.Abs(a), math.Abs(b))*1e-12
}
