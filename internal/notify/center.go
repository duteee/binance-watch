package notify

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

var ErrConflict = errors.New("订阅已被修改，请重新读取后操作")
var ErrUnavailable = errors.New("通知存储暂不可用")

type View struct {
	Settings
	Account     string      `json:"account"`
	Channels    []Channel   `json:"channels"`
	Events      []EventType `json:"events"`
	Fields      []string    `json:"fields"`
	Recent      []Record    `json:"recent"`
	Dropped     uint64      `json:"dropped"`
	Suppressed  uint64      `json:"suppressed"`
	Warning     string      `json:"warning,omitempty"`
	Reliability Reliability `json:"reliability"`
}
type Record struct {
	ID       int64  `json:"id"`
	Kind     string `json:"kind"`
	Channel  string `json:"channel"`
	State    string `json:"state"`
	Code     string `json:"code,omitempty"`
	Receipt  string `json:"receipt,omitempty"`
	Message  string `json:"message"`
	Created  int64  `json:"createdAt"`
	Updated  int64  `json:"updatedAt"`
	Attempts int    `json:"attempts"`
}

type accountState struct {
	rules                        atomic.Pointer[subscriptions]
	dropped, suppressed          atomic.Uint64
	buffered, staged             atomic.Int64
	overflow, recovered, retries atomic.Uint64
}

type bufferedFact struct {
	fact    factIdentity
	version int64 // a concurrent edit can add another destination for this fact
}

type envelope struct {
	account string
	event   model.Activity
	routes  []*route
	created time.Time
	version int64
}

func (e envelope) identity() bufferedFact {
	return bufferedFact{identify(e.account, e.event, ""), e.version}
}

type Center struct {
	db       *sql.DB
	reader   *sql.DB
	accounts sync.Map // account ID -> *accountState, independent of the foreground session
	registry atomic.Pointer[map[string]*sender]
	ctx      context.Context
	managed  *channelStore
	warning  string
	edit     sync.Mutex
	intake
	closeOnce sync.Once
	cancel    context.CancelFunc
	done      sync.WaitGroup
}

func Open(db *sql.DB, transport *http.Transport) (*Center, error) {
	return OpenManaged(db, transport, "")
}

func OpenManaged(db *sql.DB, transport *http.Transport, root string) (*Center, error) {
	channels, err := loadChannels(transport)
	var managed *channelStore
	if root != "" {
		var loadErr error
		managed, channels, loadErr = loadManaged(db, transport, root, channels)
		err = errors.Join(err, loadErr)
	}
	c, openErr := newCenter(db, channels)
	if openErr != nil {
		return nil, openErr
	}
	if err != nil {
		c.warning = err.Error()
		slog.Error("外部通知渠道配置无效", "reason", c.warning)
	}
	c.managed = managed
	return c, nil
}
func newCenter(db *sql.DB, destinations []destination) (*Center, error) {
	var installed bool
	if db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='notification_instance')").Scan(&installed) != nil {
		return nil, ErrUnavailable
	}
	if _, err := db.Exec(notificationSchema); err != nil {
		// A previously initialized ledger may be temporarily read-only.
		// Keep its exact saved subscriptions and allow independent staging.
		var token string
		if !installed || db.QueryRow("SELECT token FROM notification_instance WHERE id=1").Scan(&token) != nil {
			return nil, ErrUnavailable
		}
	}
	if !installed {
		// No projection existed before this upgrade. Skip potentially years
		// of untagged records without scanning the ledger at boot.
		for _, source := range journals {
			if _, err := db.Exec("INSERT OR IGNORE INTO notification_cursor(source,last_seq) SELECT ?,coalesce(max(seq),0) FROM "+source, source); err != nil {
				// A missing cursor merely starts recovery at the first row.
				slog.Warn("通知流水进度初始化失败，将按页检查历史", "source", source)
			}
		}
	}
	c := &Center{db: db}
	channels := make(map[string]*sender)
	for _, d := range destinations {
		channels[d.ID] = &sender{destination: d, endpointKey: hash(d.endpoint), center: c, wake: make(chan struct{}, 1)}
	}
	c.registry.Store(&channels)
	rows, err := db.Query("SELECT account,version,rules FROM notification_config")
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	for rows.Next() {
		var account string
		var raw []byte
		var version int64
		var stored []storedRule
		if rows.Scan(&account, &version, &raw) != nil || json.Unmarshal(raw, &stored) != nil {
			return nil, ErrUnavailable
		}
		c.state(account).rules.Store(compileSubscriptions(version, stored))
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	rows.Close()
	c.ctx, c.cancel = context.WithCancel(context.Background())
	if len(channels) > 0 {
		c.ensureIntake()
	}
	for id := range channels {
		c.done.Go(func() { c.runChannel(id) })
	}
	return c, nil
}

func (c *Center) ensureIntake() {
	if c.reader != nil {
		return
	}
	c.reader = c.db
	if reader, err := store.OpenLedgerReader(c.db); err == nil && reader != nil {
		c.reader = reader
	}
	c.startIntake(c.ctx)
}

func (c *Center) channels() map[string]*sender {
	if current := c.registry.Load(); current != nil {
		return *current
	}
	return nil
}

func (c *Center) state(id string) *accountState {
	if v, ok := c.accounts.Load(id); ok {
		return v.(*accountState)
	}
	a := new(accountState)
	a.rules.Store(compileSubscriptions(0, nil))
	v, _ := c.accounts.LoadOrStore(id, a)
	return v.(*accountState)
}

func (c *Center) Configured() bool { return c != nil && len(c.channels()) > 0 }

func (c *Center) Close() {
	if c == nil {
		return
	}
	c.closeOnce.Do(func() {
		c.edit.Lock()
		c.life.Lock()
		c.closed = true
		c.life.Unlock()
		c.cancel()
		c.edit.Unlock()
		c.done.Wait()
		if c.reader != nil && c.reader != c.db {
			_ = c.reader.Close()
		}
		if disk := c.disk.Load(); disk != nil {
			_ = disk.close()
		}
	})
}

func (c *Center) View(account string) (View, error) {
	if c == nil {
		return View{}, ErrUnavailable
	}
	st := c.state(account)
	view := View{Settings: st.rules.Load().Settings, Account: account, Events: slices.Clone(catalog), Fields: slices.Clone(placeholders), Recent: []Record{}, Channels: []Channel{}, Warning: c.warning, Dropped: st.dropped.Load(), Suppressed: st.suppressed.Load()}
	view.Rules = cloneRules(view.Rules)
	view.Reliability = c.reliability(st)
	channels := c.channels()
	if view.Warning == "" {
		for _, rule := range view.Rules {
			if !rule.Enabled {
				continue
			}
			for _, id := range rule.Channels {
				if s := channels[id]; s == nil || !s.allows(account) {
					view.Warning = "部分启用中的订阅包含不可用渠道，发往这些渠道的消息会跳过。请检查账户授权或调整订阅。"
					break
				}
			}
			if view.Warning != "" {
				break
			}
		}
	}
	for _, ch := range channels {
		if ch.allows(account) {
			item := ch.Channel
			if item.Managed != nil {
				details := *item.Managed
				item.Managed = &details
			}
			view.Channels = append(view.Channels, item)
		}
	}
	slices.SortFunc(view.Channels, func(a, b Channel) int {
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return 0
	})
	rows, err := c.db.Query("SELECT seq,kind,channel_name,state,code,receipt,message,created,updated,attempts FROM notification_outbox WHERE account=? ORDER BY seq DESC LIMIT 50", account)
	if err != nil {
		return View{}, ErrUnavailable
	}
	defer rows.Close()
	for rows.Next() {
		var r Record
		if rows.Scan(&r.ID, &r.Kind, &r.Channel, &r.State, &r.Code, &r.Receipt, &r.Message, &r.Created, &r.Updated, &r.Attempts) != nil {
			return View{}, ErrUnavailable
		}
		view.Recent = append(view.Recent, r)
	}
	if rows.Err() != nil {
		return View{}, ErrUnavailable
	}
	return view, nil
}

func (c *Center) Save(account string, settings Settings) error {
	if c == nil {
		return ErrUnavailable
	}
	if account == "" || settings.Rules == nil {
		return errors.New("缺少订阅列表")
	}
	c.edit.Lock()
	defer c.edit.Unlock()
	available := map[string]bool{}
	for id, ch := range c.channels() {
		available[id] = ch.allows(account)
	}
	cloned := cloneRules(settings.Rules)
	st := c.state(account)
	current := st.rules.Load()
	if current.Version != settings.Version {
		return ErrConflict
	}
	if err := checkRules(cloned, available, current.since); err != nil {
		return err
	}
	stored := make([]storedRule, len(cloned))
	for i, rule := range cloned {
		since, exists := current.since[rule.fingerprint()]
		if !exists {
			since = settings.Version + 1
		}
		stored[i] = storedRule{Rule: rule, Since: since}
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return ErrUnavailable
	}
	next := compileSubscriptions(settings.Version+1, stored)
	if _, err := c.db.Exec("INSERT INTO notification_config(account,version,rules) VALUES (?,?,?) ON CONFLICT(account) DO UPDATE SET version=excluded.version,rules=excluded.rules", account, next.Version, raw); err != nil {
		return ErrUnavailable
	}
	st.rules.Store(next)
	return nil
}

// Publish does no disk, network or browser work. Only the background
// workers serialize, store, render and deliver notifications.
func (c *Center) Publish(account string, a model.Activity) {
	if a.Original != nil {
		if f, ok := c.bind(account, a, false); ok {
			if env, ok := c.restore(f); ok {
				c.push(c.state(account), env)
			}
		}
		return
	}
	st, env := c.match(account, a)
	if st != nil {
		c.push(st, env)
	}
}

func (c *Center) Test(account, mode, id string) error {
	if c == nil {
		return ErrUnavailable
	}
	c.edit.Lock()
	defer c.edit.Unlock()
	ch := c.channels()[id]
	if ch == nil || !ch.allows(account) {
		return errors.New("渠道不可用")
	}
	var u [16]byte
	rand.Read(u[:])
	a := model.Activity{Kind: "test", Key: fmt.Sprintf("%x", u), Mode: mode, TS: time.Now(), Reason: "这是一条渠道连通性测试，未触发交易。"}
	return c.enqueue(envelope{account: account, event: a, routes: []*route{{Rule: Rule{Channels: []string{id}}, key: "test"}}, created: a.TS})
}
