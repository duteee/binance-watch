package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// deliveryAdapter only deals with a single configured destination. A receipt
// switches the operation from submission to observation, including on restart.
type deliveryAdapter interface {
	deliver(ctx context.Context, key, text, receipt string) result
}
type result struct {
	state, receipt, code string
	retryAfter           time.Duration
	expires              time.Time
}
type Channel struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Managed *ChannelDetails `json:"managed,omitempty"`
}
type destination struct {
	Channel
	accounts []string
	adapter  deliveryAdapter
	endpoint string
}

func (d destination) allows(account string) bool {
	for _, a := range d.accounts {
		if a == "*" || a == account {
			return true
		}
	}
	return false
}

type caifeng struct {
	base, id, token string
	client          *http.Client
}

var (
	channelUUID   = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
	tokenFormat   = regexp.MustCompile(`^cf_[A-Za-z0-9_-]{43}$`)
	tokenVariable = regexp.MustCompile(`^BT_CAIFENG_TOKEN_[A-Z0-9_]{1,64}$`)
)

func loadChannels(transport *http.Transport) ([]destination, error) {
	raw := strings.TrimSpace(os.Getenv("BT_CAIFENG_CHANNELS"))
	if raw == "" {
		return nil, nil
	}
	var specs []struct {
		Channel
		Accounts []string `json:"accounts"`
		TokenEnv string   `json:"tokenEnv"`
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&specs) != nil || decoder.Decode(new(any)) != io.EOF || len(specs) == 0 || len(specs) > 32 {
		return nil, errors.New("原有采风配置应包含 1 至 32 个渠道")
	}
	base := strings.TrimSuffix(os.Getenv("BT_CAIFENG_URL"), "/")
	if base == "" {
		base = defaultBase
	}
	if !validBase(base) {
		return nil, errors.New("采风地址必须是外部 HTTPS 端口的根地址")
	}
	var cert []byte
	if path := os.Getenv("BT_CAIFENG_CA_FILE"); path != "" {
		var err error
		cert, err = os.ReadFile(path)
		if err != nil || len(cert) == 0 {
			return nil, errors.New("无法加载采风根证书")
		}
	}
	client, err := channelClient(transport, cert)
	if err != nil {
		return nil, err
	}
	var channels []destination
	var warnings []error
	ids, names := map[string]bool{}, map[string]bool{}
	for i, s := range specs {
		s.ID = strings.ToLower(s.ID)
		s.Name = strings.TrimSpace(s.Name)
		if !channelUUID.MatchString(s.ID) || ids[s.ID] || s.Name == "" || names[s.Name] || utf8.RuneCountInString(s.Name) > 48 || len(s.Accounts) == 0 || !tokenVariable.MatchString(s.TokenEnv) {
			return nil, fmt.Errorf("预设采风渠道 %d 的编号、名称、账户范围或令牌配置有误", i+1)
		}
		for _, a := range s.Accounts {
			if a == "" || strings.TrimSpace(a) != a {
				return nil, fmt.Errorf("采风渠道 %d 的账户范围错误", i+1)
			}
		}
		ids[s.ID], names[s.Name] = true, true
		token := os.Getenv(s.TokenEnv)
		if !tokenFormat.MatchString(token) {
			warnings = append(warnings, fmt.Errorf("采风渠道 %d 的发送令牌未配置或格式错误", i+1))
			continue
		}
		channels = append(channels, destination{s.Channel, s.Accounts, &caifeng{base, s.ID, token, client}, base})
	}
	return channels, errors.Join(warnings...)
}

const defaultBase = "https://localhost:18444"

func validBase(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || strings.ContainsAny(base, "?#") || strings.HasSuffix(base, ":") {
		return false
	}
	if u.Port() == "" {
		return true
	}
	port, err := strconv.Atoi(u.Port())
	return err == nil && port > 0 && port <= 65535 && port != 18443
}

func channelClient(transport *http.Transport, cert []byte) (*http.Client, error) {
	if transport == nil {
		transport = &http.Transport{}
	}
	tr := transport.Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if len(cert) > 0 {
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(cert) {
			return nil, errors.New("请提供 PEM 格式的采风根证书")
		}
		tr.TLSClientConfig.RootCAs = roots
	}
	return &http.Client{Transport: tr, Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

func (c *caifeng) deliver(ctx context.Context, key, text, receipt string) result {
	target := c.base + "/v1/notify/channels/" + c.id + "/messages"
	method, status := http.MethodPost, http.StatusAccepted
	var body io.Reader
	if receipt == "" {
		payload, _ := json.Marshal(map[string]string{"text": text})
		if !validMessage(text) || len(payload) > 32<<10 {
			return result{state: "failed", code: "invalid_text"}
		}
		body = bytes.NewReader(payload)
	} else {
		if !channelUUID.MatchString(receipt) {
			return result{state: "failed", code: "invalid_receipt"}
		}
		target += "/" + receipt
		method, status = http.MethodGet, http.StatusOK
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return result{state: "failed", code: "invalid_endpoint"}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
	}
	// Never return remote error strings, response bodies, headers or URL errors.
	retry := result{state: "retrying", code: "connection"}
	resp, err := c.client.Do(req)
	if err != nil {
		return retry
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	if err != nil {
		return retry
	}
	if resp.StatusCode != status {
		var failure struct {
			Error struct {
				Retryable *bool `json:"retryable"`
			} `json:"error"`
		}
		parsed := json.Unmarshal(data, &failure) == nil
		retry.code = fmt.Sprintf("http_%d", resp.StatusCode)
		switch resp.StatusCode {
		case 400, 401, 403, 404, 409, 413, 415, 422:
			retry.state = "failed"
		default:
			canRetry := resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500
			if parsed && failure.Error.Retryable != nil {
				canRetry = *failure.Error.Retryable
			}
			if !canRetry {
				retry.state = "failed"
			}
		}
		if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
			retry.retryAfter = time.Duration(min(n, 3600)) * time.Second
		}
		return retry
	}
	var got struct {
		ID      string    `json:"id"`
		Channel string    `json:"channel_id"`
		Status  string    `json:"status"`
		Expires time.Time `json:"expires_at"`
		Next    time.Time `json:"next_attempt_at"`
	}
	if json.Unmarshal(data, &got) != nil || !channelUUID.MatchString(got.ID) || got.Channel != c.id || receipt != "" && got.ID != receipt || got.Expires.IsZero() {
		return result{state: "retrying", code: "invalid_response"}
	}
	out := result{state: got.Status, receipt: got.ID, expires: got.Expires}
	switch got.Status {
	case "pending", "sending":
		out.state = "accepted"
		out.retryAfter = min(time.Minute, max(0, time.Until(got.Next)))
	case "failed", "cancelled":
		out.code = "channel_" + got.Status
	case "sent":
	default:
		return result{state: "retrying", code: "invalid_status"}
	}
	return out
}
func validMessage(s string) bool {
	return strings.TrimSpace(s) != "" && !strings.ContainsRune(s, 0) && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 2000
}
