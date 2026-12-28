package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const channelID = "01234567-89ab-4cde-a123-123456789abc"
const otherID = "11234567-89ab-4cde-a123-123456789abc"
const receiptID = "fedcba98-7654-4321-9a87-123456789abc"

func receipt(status string) string {
	return fmt.Sprintf(`{"id":%q,"channel_id":%q,"status":%q,"attempts":1,"created_at":%q,"expires_at":%q}`, receiptID, channelID, status, time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Add(24*time.Hour).Format(time.RFC3339))
}
func TestCaifengContract(t *testing.T) {
	key := "event-key"
	token := "cf_" + strings.Repeat("A", 43)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("incorrect authentication")
		}
		path := "/v1/notify/channels/" + channelID + "/messages"
		switch r.Method {
		case "POST":
			var body map[string]any
			if r.URL.Path != path || r.Header.Get("Idempotency-Key") != key || r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["text"] != "委托已提交" {
				t.Error("unexpected submission")
			}
			w.WriteHeader(202)
			fmt.Fprint(w, receipt("pending"))
		case "GET":
			if r.URL.Path != path+"/"+receiptID || r.Header.Get("Idempotency-Key") != "" {
				t.Error("unexpected receipt request")
			}
			fmt.Fprint(w, receipt("sent"))
		default:
			t.Error("wrong method")
		}
	}))
	defer srv.Close()
	c := caifeng{base: srv.URL, client: srv.Client(), id: channelID, token: token}
	res := c.deliver(context.Background(), key, "委托已提交", "")
	if res.state != "accepted" || res.receipt != receiptID {
		t.Fatal(res)
	}
	if final := c.deliver(context.Background(), key, "", res.receipt); final.state != "sent" {
		t.Fatal(final)
	}
}
func TestCaifengRejectsBadResponses(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{202, strings.ReplaceAll(receipt("sent"), channelID, otherID), "retrying"},
		{202, receipt("failed"), "failed"}, {202, receipt("cancelled"), "cancelled"},
		{202, "{}", "retrying"}, {202, receipt("sending"), "accepted"},
		{429, "", "retrying"}, {503, "", "retrying"}, {401, `{"error":{"message":"sensitive"}}`, "failed"},
		{409, "", "failed"}, {400, `{"error":{"retryable":false}}`, "failed"},
		{503, `{"error":{"retryable":false}}`, "failed"}, {503, `{"error":{"retryable":true}}`, "retrying"},
		{401, `{"error":{"retryable":true}}`, "failed"},
	} {
		s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) }))
		c := caifeng{base: s.URL, client: s.Client(), id: channelID, token: "sensitive"}
		res := c.deliver(context.Background(), "k", "内容", "")
		s.Close()
		if res.state != tc.want || strings.Contains(fmt.Sprint(res), "sensitive") {
			t.Fatalf("response %d %+v", tc.status, res)
		}
	}
}
func TestChannelEnvironment(t *testing.T) {
	t.Setenv("BT_CAIFENG_CHANNELS", `[{"id":"`+channelID+`","name":"值班","accounts":["default-paper"],"tokenEnv":"BT_CAIFENG_TOKEN_A"}]`)
	t.Setenv("BT_CAIFENG_TOKEN_A", "cf_"+strings.Repeat("A", 43))
	t.Setenv("BT_CAIFENG_CA_FILE", "")
	for _, u := range []string{"http://example.com", "https://x:y@localhost:18444", "https://localhost:18443", "https://localhost:18444/path", "https://localhost:18444?x=secret"} {
		t.Setenv("BT_CAIFENG_URL", u)
		if _, err := loadChannels(nil); err == nil {
			t.Fatalf("accepted %q", u)
		}
	}
	t.Setenv("BT_CAIFENG_URL", "")
	ch, err := loadChannels(nil)
	if err != nil || len(ch) != 1 || !ch[0].allows("default-paper") || ch[0].allows("default-live") {
		t.Fatal(err)
	}
	t.Setenv("BT_CAIFENG_TOKEN_A", "unsafe")
	if _, err := loadChannels(nil); err == nil || strings.Contains(err.Error(), "unsafe") {
		t.Fatal("unsafe credential handling")
	}
	t.Setenv("BT_CAIFENG_TOKEN_B", "cf_"+strings.Repeat("B", 43))
	t.Setenv("BT_CAIFENG_CHANNELS", `[{"id":"`+channelID+`","name":"A","accounts":["a"],"tokenEnv":"BT_CAIFENG_TOKEN_A"},{"id":"`+otherID+`","name":"B","accounts":["b"],"tokenEnv":"BT_CAIFENG_TOKEN_B"}]`)
	valid, warning := loadChannels(nil)
	if warning == nil || len(valid) != 1 || valid[0].ID != otherID || valid[0].allows("a") {
		t.Fatal("a missing token affected another channel or changed its scope")
	}
}
