package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"
)

// Notifier 预留告警通道：通用/飞书 Webhook + Telegram。
// 未配置时为空操作，绝不阻塞交易主链路：单 worker goroutine 消费有界队列
// （原实现每条消息无上限地 go Send，通知风暴时协程数不可控）。
type Notifier struct {
	webhook string
	client  *http.Client
	queue   chan notifyMsg
}

type notifyMsg struct{ title, text string }

const notifyQueueSize = 128

func New(webhookFromConfig string, transport *http.Transport) *Notifier {
	n := &Notifier{webhook: webhookFromConfig, client: &http.Client{Timeout: 5 * time.Second}, queue: make(chan notifyMsg, notifyQueueSize)}
	if transport != nil {
		n.client.Transport = transport
	}
	go n.worker()
	return n
}

func (n *Notifier) worker() {
	for m := range n.queue {
		n.Send(m.title, m.text)
	}
}

// SendAsync 非阻塞投递：队列满则丢弃并记日志，绝不反压调用方（交易主链路）。
func (n *Notifier) SendAsync(title, text string) {
	select {
	case n.queue <- notifyMsg{title, text}:
	default:
		slog.Debug("notify queue full, dropping message", "title", title)
	}
}

func (n *Notifier) Send(title, text string) {
	msg := title + "\n" + text
	tgToken := os.Getenv("TELEGRAM_BOT_TOKEN")
	tgChat := os.Getenv("TELEGRAM_CHAT_ID")
	if tgToken != "" && tgChat != "" {
		body := map[string]any{"chat_id": tgChat, "text": msg}
		if err := n.postJSON("https://api.telegram.org/bot"+tgToken+"/sendMessage", body); err != nil {
			slog.Warn("telegram notify failed", "err", err)
		}
	}
	if n.webhook == "" {
		return
	}
	// 飞书自定义机器人文本消息格式；通用 Webhook 接收端可忽略多余字段。
	body := map[string]any{
		"msg_type": "text",
		"content":  map[string]string{"text": msg},
		"title":    title,
		"text":     msg,
	}
	if err := n.postJSON(n.webhook, body); err != nil {
		slog.Warn("webhook notify failed", "err", err)
	}
}

// postJSON 发送 JSON 并以 HTTP 状态判定成败；调用方均为异步路径，失败只记日志不向上抛。
func (n *Notifier) postJSON(url string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return errors.New("invalid notification endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.client.Do(req)
	if err != nil {
		// A wrapped url.Error includes the Telegram token or webhook secret.
		return errors.New("notification request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("notify http %d", resp.StatusCode)
	}
	return nil
}
