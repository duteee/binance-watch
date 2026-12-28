package notify

import (
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"binance-trader/internal/profiles"
)

// A managed ID is local and unique to one account binding. Never key the
// delivery worker by the external UUID, which two accounts may legitimately share.
type ChannelDetails struct {
	RemoteID string `json:"remoteId"`
	Address  string `json:"address"`
	CustomCA bool   `json:"customCA"`
	Version  int64  `json:"version"`
}

type ChannelInput struct {
	ID          string `json:"id"`
	Version     int64  `json:"version"`
	Name        string `json:"name"`
	RemoteID    string `json:"remoteId"`
	Address     string `json:"address"`
	Token       string `json:"token"`
	Certificate string `json:"certificate"`
	ClearCA     bool   `json:"clearCA"`
}

type channelStore struct {
	root      string
	transport *http.Transport
	vault     cipher.AEAD
}

func (q *ChannelInput) build(account string, tr *http.Transport) (destination, error) {
	q.Name = strings.TrimSpace(q.Name)
	q.RemoteID = strings.ToLower(strings.TrimSpace(q.RemoteID))
	q.Address = strings.TrimSuffix(strings.TrimSpace(q.Address), "/")
	if q.Address == "" {
		q.Address = defaultBase
	}
	if q.Name == "" || utf8.RuneCountInString(q.Name) > 48 || strings.IndexFunc(q.Name, unicode.IsControl) >= 0 || strings.Contains(q.Name, "cf_") {
		return destination{}, errors.New("请输入 1 至 48 个字符的渠道名称，不要填写令牌")
	}
	if !channelUUID.MatchString(q.RemoteID) {
		return destination{}, errors.New("请填写采风管理端显示的渠道编号")
	}
	if !validBase(q.Address) || len(q.Address) > 512 || strings.Contains(strings.ToLower(q.Address), "cf_") {
		return destination{}, errors.New("请输入采风外部 HTTPS 根地址，不能包含路径、密钥或管理端口")
	}
	if !tokenFormat.MatchString(q.Token) {
		return destination{}, errors.New("请填写有效的采风发送令牌")
	}
	if len(q.Certificate) > 64<<10 || strings.Contains(q.Certificate, "PRIVATE KEY") {
		return destination{}, errors.New("仅支持不超过 64 KiB 的根证书，请勿上传私钥")
	}
	client, err := channelClient(tr, []byte(q.Certificate))
	if err != nil {
		return destination{}, err
	}
	meta := &ChannelDetails{RemoteID: q.RemoteID, Address: q.Address, CustomCA: q.Certificate != "", Version: q.Version}
	return destination{Channel: Channel{ID: q.ID, Name: q.Name, Managed: meta}, accounts: []string{account},
		adapter: &caifeng{q.Address, q.RemoteID, q.Token, client}, endpoint: q.Address}, nil
}

func (m *channelStore) decode(account, id string, blob []byte) (ChannelInput, error) {
	var q ChannelInput
	if m.vault == nil || len(blob) < m.vault.Overhead() {
		return q, ErrUnavailable
	}
	raw, err := m.vault.Open(nil, nil, blob, []byte(account+"|"+id))
	defer clear(raw)
	if err != nil || json.Unmarshal(raw, &q) != nil || q.ID != id || !channelUUID.MatchString(id) || q.Version < 1 {
		return q, ErrUnavailable
	}
	return q, nil
}

func loadManaged(db *sql.DB, tr *http.Transport, root string, existing []destination) (*channelStore, []destination, error) {
	m := &channelStore{root: root, transport: tr}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS notification_channels(id TEXT PRIMARY KEY,account TEXT NOT NULL,secret BLOB NOT NULL)`); err != nil {
		return nil, existing, ErrUnavailable
	}
	rows, err := db.Query("SELECT id,account,secret FROM notification_channels")
	if err != nil {
		return nil, existing, ErrUnavailable
	}
	defer rows.Close()
	ids := map[string]bool{}
	for _, ch := range existing {
		ids[ch.ID] = true
	}
	var warning error
	for rows.Next() {
		if m.vault == nil {
			m.vault, err = profiles.ChannelCipher(root, false)
			if err != nil {
				return nil, existing, err
			}
		}
		var id, account string
		var blob []byte
		if rows.Scan(&id, &account, &blob) != nil {
			return nil, existing, ErrUnavailable
		}
		q, err := m.decode(account, id, blob)
		d, buildErr := q.build(account, tr)
		if err != nil || buildErr != nil || ids[id] {
			warning = errors.New("部分消息渠道无法验证，请检查消息密钥与数据备份")
			continue
		}
		existing = append(existing, d)
		ids[id] = true
	}
	if rows.Err() != nil {
		return nil, existing, ErrUnavailable
	}
	return m, existing, warning
}

func (c *Center) editable(account, id string, version int64) (*sender, error) {
	ch := c.channels()[id]
	if ch == nil || ch.Managed == nil || !ch.allows(account) || version != ch.Managed.Version {
		return nil, ErrConflict
	}
	return ch, nil
}

func (c *Center) SaveChannel(account string, q ChannelInput) error {
	if c == nil || c.managed == nil || account == "" {
		return ErrUnavailable
	}
	c.edit.Lock()
	defer c.edit.Unlock()
	if c.ctx.Err() != nil {
		return ErrUnavailable
	}
	m := c.managed
	var prior *sender
	if q.ID == "" {
		if q.Version != 0 {
			return ErrConflict
		}
		var id [16]byte
		rand.Read(id[:])
		q.ID = fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	} else {
		var err error
		prior, err = c.editable(account, q.ID, q.Version)
		if err != nil {
			return err
		}
		var blob []byte
		if c.db.QueryRow("SELECT secret FROM notification_channels WHERE id=? AND account=?", q.ID, account).Scan(&blob) != nil {
			return ErrUnavailable
		}
		old, err := m.decode(account, q.ID, blob)
		if err != nil {
			return err
		}
		if q.Address == "" {
			q.Address = old.Address
		}
		if q.RemoteID == "" {
			q.RemoteID = old.RemoteID
		}
		if old.RemoteID != q.RemoteID || old.Address != q.Address {
			return errors.New("更换接收地址或编号请新建渠道并重新选择订阅")
		}
		if q.Token == "" {
			if q.ClearCA || q.Certificate != "" {
				return errors.New("更换根证书时请重新填写发送令牌")
			}
			q.Token = old.Token
		}
		if q.Certificate == "" && !q.ClearCA {
			q.Certificate = old.Certificate
		}
	}
	q.ClearCA = false
	q.Version++
	d, err := q.build(account, m.transport)
	if err != nil {
		return err
	}
	count := 0
	for id, other := range c.channels() {
		if id == q.ID || !other.allows(account) {
			continue
		}
		count++
		remoteID := id
		if other.Managed != nil {
			remoteID = other.Managed.RemoteID
		}
		if other.Name == d.Name || remoteID == q.RemoteID && other.endpoint == q.Address {
			return errors.New("此账户已存在同名渠道或相同接收地址和编号")
		}
	}
	if count >= 32 {
		return errors.New("每个账户最多可配置 32 个消息渠道")
	}
	if m.vault == nil {
		m.vault, err = profiles.ChannelCipher(m.root, true)
		if err != nil {
			return err
		}
	}
	raw, err := json.Marshal(q)
	if err != nil {
		return ErrUnavailable
	}
	defer clear(raw)
	secret := m.vault.Seal(nil, nil, raw, []byte(account+"|"+q.ID))
	var res sql.Result
	if prior == nil {
		res, err = c.db.Exec("INSERT INTO notification_channels VALUES(?,?,?)", q.ID, account, secret)
	} else {
		res, err = c.db.Exec("UPDATE notification_channels SET secret=? WHERE id=? AND account=?", secret, q.ID, account)
	}
	if err != nil {
		return ErrUnavailable
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrUnavailable
	}
	next := maps.Clone(c.channels())
	updated := &sender{destination: d, endpointKey: hash(d.endpoint), center: c, wake: make(chan struct{}, 1)}
	if prior != nil {
		updated.wake = prior.wake
	}
	next[q.ID] = updated
	c.ensureIntake()
	c.registry.Store(&next)
	if prior == nil {
		id := q.ID
		c.done.Go(func() { c.runChannel(id) })
	} else {
		wake(prior.wake)
	}
	return nil
}

func (c *Center) DeleteChannel(account, id string, version int64) error {
	if c == nil || c.managed == nil {
		return ErrUnavailable
	}
	c.edit.Lock()
	defer c.edit.Unlock()
	if c.ctx.Err() != nil {
		return ErrUnavailable
	}
	ch, err := c.editable(account, id, version)
	if err != nil {
		return err
	}
	for _, r := range c.state(account).rules.Load().Rules {
		if slices.Contains(r.Channels, id) {
			return errors.New("请先从所有订阅中移除此渠道")
		}
	}
	var pending bool
	if c.db.QueryRow("SELECT EXISTS(SELECT 1 FROM notification_outbox WHERE channel=? AND due>0)", id).Scan(&pending) != nil {
		return ErrUnavailable
	}
	if pending {
		return errors.New("此渠道还有待投递消息，请等待投递完成")
	}
	res, err := c.db.Exec("DELETE FROM notification_channels WHERE id=? AND account=?", id, account)
	if err != nil {
		return ErrUnavailable
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrUnavailable
	}
	next := maps.Clone(c.channels())
	delete(next, id)
	c.registry.Store(&next)
	wake(ch.wake)
	return nil
}
