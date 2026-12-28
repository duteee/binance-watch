package notify

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestManagedChannelsHotStartAndIsolation(t *testing.T) {
	t.Setenv("BT_CAIFENG_CHANNELS", "")
	t.Setenv("BT_MASTER_KEY", "")
	db, root := notificationDB(t), t.TempDir()
	tokenA, tokenB := "cf_"+strings.Repeat("a", 43), "cf_"+strings.Repeat("b", 43)
	var attempts atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error("invalid body")
		}
		want := tokenA
		if strings.Contains(body.Text, "second") {
			want = tokenB
		}
		if r.Header.Get("Authorization") != "Bearer "+want || r.Method != "POST" || !strings.Contains(r.URL.Path, channelID) {
			t.Error("delivery crossed accounts")
		}
		attempts.Add(1)
		w.WriteHeader(202)
		fmt.Fprint(w, receipt("sent"))
	}))
	defer server.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	open := func() *Center {
		c, err := OpenManaged(db, nil, root)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return c
	}
	c := open()
	if c.Configured() {
		t.Fatal("expected empty center")
	}
	input := ChannelInput{Name: "观察", Token: tokenA, RemoteID: channelID, Address: server.URL, Certificate: string(ca)}
	add := func(account string, q ChannelInput) Channel {
		t.Helper()
		if err := c.SaveChannel(account, q); err != nil {
			t.Fatal(err)
		}
		view := centerView(t, c, account)
		encoded, _ := json.Marshal(view)
		if len(view.Channels) != 1 || bytes.Contains(encoded, []byte("cf_")) || bytes.Contains(encoded, []byte("BEGIN CERTIFICATE")) {
			t.Fatal("secret leaked or missing channel")
		}
		return view.Channels[0]
	}
	a := add("first", input)
	if !c.Configured() || a.Managed == nil || len(centerView(t, c, "second").Channels) > 0 {
		t.Fatal("ownership or startup failed")
	}
	if err := c.SaveChannel("first", input); err == nil {
		t.Fatal("duplicate binding")
	}
	input.Token = tokenB
	b := add("second", input)
	if a.ID == b.ID || attempts.Load() != 0 {
		t.Fatal("unexpected delivery or shared identity")
	}
	if err := c.DeleteChannel("first", b.ID, b.Managed.Version); !errors.Is(err, ErrConflict) {
		t.Fatal("cross-account deletion")
	}
	input.ID, input.Version, input.Token, input.Certificate = b.ID, b.Managed.Version, "", ""
	if err := c.SaveChannel("first", input); !errors.Is(err, ErrConflict) {
		t.Fatal("cross-account edit")
	}
	input.Address = "https://elsewhere.invalid"
	if err := c.SaveChannel("second", input); err == nil {
		t.Fatal("redirected stored secret")
	}
	input.Address = server.URL
	input.ClearCA = true
	if err := c.SaveChannel("second", input); err == nil {
		t.Fatal("reused token with new trust root")
	}
	input.ClearCA = false
	input.Name = "renamed"
	b = add("second", input)
	if err := c.SaveChannel("second", input); !errors.Is(err, ErrConflict) {
		t.Fatal("stale edit")
	}
	var raw []byte
	if err := db.QueryRow("SELECT secret FROM notification_channels WHERE account='second'").Scan(&raw); err != nil || bytes.Contains(raw, []byte(tokenB)) || bytes.Contains(raw, ca) {
		t.Fatal("plaintext channel data")
	}
	for account, ch := range map[string]Channel{"first": a, "second": b} {
		if err := c.Save(account, Settings{Rules: []Rule{subscription(ch.ID)}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.DeleteChannel("first", a.ID, 1); err == nil {
		t.Fatal("deleted subscribed channel")
	}
	c.Publish("first", submitted("first"))
	awaitView(t, c, "first", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "sent" })
	c.Close()
	c = open()
	if v := centerView(t, c, "second"); len(v.Channels) != 1 || v.Channels[0].Name != "renamed" || len(v.Recent) != 0 {
		t.Fatal("restore failed")
	}
	c.Publish("second", submitted("second"))
	awaitView(t, c, "second", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "sent" })
	if attempts.Load() != 2 {
		t.Fatalf("unexpected attempts %d", attempts.Load())
	}
	if err := c.Save("first", Settings{Version: 1, Rules: []Rule{}}); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteChannel("first", a.ID, 1); err != nil {
		t.Fatal(err)
	}
	if len(centerView(t, c, "first").Channels) != 0 || len(centerView(t, c, "second").Channels) != 1 {
		t.Fatal("delete crossed accounts")
	}
}

func TestChannelEditConcurrentWithTradingAndRejectedWrites(t *testing.T) {
	t.Setenv("BT_CAIFENG_CHANNELS", "")
	t.Setenv("BT_MASTER_KEY", "")
	db := notificationDB(t)
	c, err := OpenManaged(db, nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for range 1000 {
				c.Publish("paper", submitted("test"))
				c.Capture("paper", submitted("test"))
				_ = c.Configured()
			}
		})
	}
	input := ChannelInput{Name: "desk", Token: "cf_" + strings.Repeat("a", 43), RemoteID: channelID}
	if err := c.SaveChannel("paper", input); err != nil {
		t.Fatal(err)
	}
	ch := centerView(t, c, "paper").Channels[0]
	input.ID, input.Version, input.Name = ch.ID, 1, "new"
	if _, err := db.Exec(`CREATE TRIGGER prevent_edits BEFORE UPDATE ON notification_channels BEGIN SELECT RAISE(ABORT,'storage offline'); END`); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveChannel("paper", input); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if centerView(t, c, "paper").Channels[0].Name != ch.Name {
		t.Fatal("failed update published")
	}
	readers.Wait()
}
