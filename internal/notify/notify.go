package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"
)

// Notifier 预留告警通道：通用/飞书 Webhook + Telegram。
// 未配置时为空操作，绝不阻塞交易主链路（goroutine 异步发送）。
type Notifier struct {
	webhook string
	client  *http.Client
}

func New(webhookFromConfig string) *Notifier {
	wh := webhookFromConfig
	if v := os.Getenv("BT_WEBHOOK_URL"); v != "" {
		wh = v
	}
	return &Notifier{webhook: wh, client: &http.Client{Timeout: 5 * time.Second}}
}

func (n *Notifier) SendAsync(title, text string) {
	go n.Send(title, text)
}

func (n *Notifier) Send(title, text string) {
	msg := title + "`B`n" + text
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

func (n *Notifier) postJSON(url string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("notify http %d", resp.StatusCode)
	}
	return nil
}
