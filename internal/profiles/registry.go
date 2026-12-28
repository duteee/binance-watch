// Package profiles stores account metadata and encrypted credentials separately
// from trading ledgers. The caller owns the SQL connection and data-directory lock.
package profiles

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Profile is safe to return to clients. Capital is the opening amount only.
// A zero amount uses the server configuration when initializing the ledger.
type Profile struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Mode       string  `json:"mode"`
	Capital    float64 `json:"capital"`
	Default    bool    `json:"default"`
	Archived   bool    `json:"archived"`
	Background bool    `json:"background"`
}

type Registry struct {
	db      *sql.DB
	keyPath string
	mu      sync.Mutex
	vault   *vault
}

var (
	validID          = regexp.MustCompile(`^(default-(paper|demo|live)|acct-[a-f0-9]{32})$`)
	errMissing       = errors.New("账户不存在或已归档")
	errDuplicate     = errors.New("该密钥已绑定其他账户，请勿跨账户或跨环境复用")
	errCorrupt       = errors.New("账户记录无效，请检查数据库备份")
	errIdentity      = errors.New("币安账户身份与账本不符或已绑定其他账本，请核对账户或使用独立子账户")
	errIdentityStore = errors.New("币安账户绑定检查失败，请核查本地数据库")
)

const schema = `
CREATE TABLE IF NOT EXISTS profiles (
	id TEXT PRIMARY KEY NOT NULL,
	name TEXT COLLATE NOCASE UNIQUE NOT NULL,
	mode TEXT NOT NULL CHECK(mode IN ('paper','demo','live')),
	capital REAL NOT NULL CHECK(capital >= 0),
	is_default INTEGER NOT NULL CHECK(is_default IN (0,1)),
	archived INTEGER NOT NULL DEFAULT 0 CHECK(archived IN (0,1)),
	credentials BLOB,
	key_tag BLOB UNIQUE,
	secret_tag BLOB UNIQUE,
	CHECK ((is_default=1 AND id='default-'||mode AND capital=0 AND archived=0)
	    OR (is_default=0 AND id GLOB 'acct-*' AND (mode!='paper' OR capital>0))),
	CHECK (((is_default=1 OR mode='paper') AND credentials IS NULL AND key_tag IS NULL AND secret_tag IS NULL)
	    OR (is_default=0 AND mode!='paper' AND credentials IS NOT NULL AND key_tag IS NOT NULL AND secret_tag IS NOT NULL))
);
CREATE TABLE IF NOT EXISTS profile_selection (
	singleton INTEGER PRIMARY KEY CHECK(singleton=1),
	account_id TEXT NOT NULL REFERENCES profiles(id)
);
CREATE TABLE IF NOT EXISTS profile_exchange_identities (
	account_id TEXT PRIMARY KEY NOT NULL REFERENCES profiles(id),
	fingerprint BLOB NOT NULL UNIQUE CHECK(length(fingerprint)=32)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS profile_background (
	account_id TEXT PRIMARY KEY NOT NULL REFERENCES profiles(id)
) WITHOUT ROWID;` + startupModeSchema

const startupModeSchema = `
CREATE TABLE IF NOT EXISTS startup_mode (
	singleton INTEGER PRIMARY KEY CHECK(singleton=1),
	mode TEXT NOT NULL
);`

const saveStartupMode = "INSERT OR REPLACE INTO startup_mode(singleton,mode) VALUES(1,?)"

const columns = `id, name, mode, capital, is_default, archived,
	EXISTS(SELECT 1 FROM profile_background b WHERE b.account_id=profiles.id)`

func Open(db *sql.DB, root, initialMode string) (*Registry, error) {
	if db == nil || root == "" {
		return nil, errors.New("未指定账户数据库或目录")
	}
	switch initialMode {
	case "", "off":
		// Legacy and read-only services do not execute this selection.
		initialMode = "paper"
	case "paper", "demo", "live":
	default:
		return nil, errors.New("初始交易环境无效")
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(schema); err != nil {
		return nil, err
	}
	var count int
	if err = tx.QueryRow("SELECT count(*) FROM profiles").Scan(&count); err != nil {
		return nil, err
	}
	if count == 0 {
		if _, err = tx.Exec(`INSERT INTO profiles(id,name,mode,capital,is_default) VALUES
		    ('default-paper','默认本地模拟','paper',0,1),
		    ('default-demo','默认官方模拟','demo',0,1),
		    ('default-live','默认实盘','live',0,1)`); err != nil {
			return nil, err
		}
		if _, err = tx.Exec("INSERT INTO profile_selection VALUES(1,?)", "default-"+initialMode); err != nil {
			return nil, err
		}
	}
	r := &Registry{db: db, keyPath: filepath.Join(root, "profiles.key")}
	if err = r.verify(tx); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return r, nil
}

// A missing master key, orphaned selection or corrupt signed account must not
// cause a fallback to another account, even if the affected account is archived.
func (r *Registry) verify(tx *sql.Tx) error {
	var defaults, signed int
	err := tx.QueryRow("SELECT count(*) FILTER (WHERE is_default=1), count(credentials) FROM profiles").Scan(&defaults, &signed)
	if err != nil {
		return err
	}
	if defaults != 3 {
		return errCorrupt
	}
	var orphan bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM profile_background b
		LEFT JOIN profiles p ON p.id=b.account_id WHERE p.archived IS NOT 0)`).Scan(&orphan); err != nil || orphan {
		return errCorrupt
	}
	var id string
	if err = tx.QueryRow(selectedSQL).Scan(&id); err != nil || !validID.MatchString(id) {
		return errCorrupt
	}
	if signed > 0 || os.Getenv("BT_MASTER_KEY") != "" {
		r.vault, err = openVault(r.keyPath, false)
		if err != nil {
			return err
		}
	}
	rows, err := tx.Query("SELECT " + columns + ", credentials, key_tag, secret_tag FROM profiles")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p Profile
		var s sealed
		if err = rows.Scan(&p.ID, &p.Name, &p.Mode, &p.Capital, &p.Default, &p.Archived, &p.Background, &s.blob, &s.keyTag, &s.secretTag); err != nil {
			return err
		}
		if !validID.MatchString(p.ID) || p.Default != (p.ID == "default-"+p.Mode) || !validName(p.Name) ||
			!validCapital(p.Capital, p.Mode, p.Default) {
			return errCorrupt
		}
		if _, _, err = r.vault.decode(p.ID, p.Mode, p.Default, s); err != nil {
			return err
		}
	}
	return rows.Err()
}

func validName(name string) bool {
	return name != "" && strings.TrimSpace(name) == name && utf8.ValidString(name) && utf8.RuneCountInString(name) <= 64 && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (r *Registry) checkName(name string) error {
	if !validName(name) {
		return errors.New("账户名应为 1 至 64 个字符，不能有控制字符")
	}
	// Names are public. Reject an accidental paste before binding the name to SQL.
	if err := r.CheckCredentials(name, name); err != nil {
		return errors.New("无法使用该账户名，请检查是否误填凭据")
	}
	return nil
}

func validCapital(v float64, mode string, def bool) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && (def || mode != "paper" || v > 0)
}

func scanProfile(row interface{ Scan(...any) error }) (Profile, error) {
	var p Profile
	err := row.Scan(&p.ID, &p.Name, &p.Mode, &p.Capital, &p.Default, &p.Archived, &p.Background)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, errMissing
	}
	return p, err
}

func (r *Registry) List() ([]Profile, error) {
	rows, err := r.db.Query("SELECT " + columns + " FROM profiles ORDER BY archived,rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Profile{}
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *Registry) Get(id string) (Profile, error) {
	if !validID.MatchString(id) {
		return Profile{}, errMissing
	}
	return scanProfile(r.db.QueryRow("SELECT "+columns+" FROM profiles WHERE id=?", id))
}

const selectedSQL = `SELECT p.id FROM profiles p JOIN profile_selection s ON p.id=s.account_id WHERE s.singleton=1 AND p.archived=0`

func (r *Registry) Selected() (string, error) {
	var id string
	err := r.db.QueryRow(selectedSQL).Scan(&id)
	if err != nil || !validID.MatchString(id) {
		return "", errCorrupt
	}
	return id, nil
}

func (r *Registry) Select(id string) error {
	return selectProfile(r.db, id)
}

func selectProfile(db writer, id string) error {
	if !validID.MatchString(id) {
		return errMissing
	}
	return updateOne(db, `UPDATE profile_selection SET account_id=? WHERE singleton=1 AND EXISTS
		(SELECT 1 FROM profiles WHERE id=? AND archived=0)`, errMissing, id, id)
}

func (r *Registry) StartupMode() (string, error) {
	var previous string
	err := r.db.QueryRow(`SELECT coalesce((SELECT mode FROM startup_mode WHERE singleton=1),'')`).Scan(&previous)
	return previous, err
}

// RecordLegacyStartup marks an intervening off or single-market run without
// opening the credential vault or changing account and background selections.
func RecordLegacyStartup(db *sql.DB) error {
	if _, err := db.Exec(startupModeSchema); err != nil {
		return err
	}
	_, err := db.Exec(saveStartupMode, "legacy")
	return err
}

// CommitStartup records both choices only after all required desks are ready.
func (r *Registry) CommitStartup(id, mode string) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = selectProfile(tx, id); err != nil {
		return err
	}
	if _, err = tx.Exec(saveStartupMode, mode); err != nil {
		return err
	}
	return tx.Commit()
}

// Background is opt-in even for default profiles and earlier databases. Only
// the manager can decide when outstanding work has been safely drained.
func (r *Registry) SetBackground(id string, enabled bool) error {
	if !validID.MatchString(id) {
		return errMissing
	}
	if enabled {
		return updateOne(r.db, `INSERT INTO profile_background(account_id)
			SELECT id FROM profiles WHERE id=? AND archived=0
			ON CONFLICT(account_id) DO UPDATE SET account_id=excluded.account_id`, errMissing, id)
	}
	return updateOne(r.db, `DELETE FROM profile_background WHERE account_id=? AND EXISTS
		(SELECT 1 FROM profiles WHERE id=? AND archived=0)`, errMissing, id, id)
}

// Create does not activate a new account. The secret is encrypted before any
// bind to SQLite, so temp tables and the WAL never receive the plaintext.
func (r *Registry) Create(name, mode string, capital float64, key, secret string) (Profile, error) {
	name = strings.TrimSpace(name)
	if err := r.checkName(name); err != nil {
		return Profile{}, err
	}
	if !validCapital(capital, mode, false) {
		return Profile{}, errors.New("初始金额无效，本地模拟本金必须大于零")
	}
	switch mode {
	case "paper":
		if key != "" || secret != "" {
			return Profile{}, errors.New("本地模拟账户不能设置密钥")
		}
	case "demo", "live":
		if !validPair(key, secret) {
			return Profile{}, errors.New("请填写有效且互不相同的 API Key 和 Secret")
		}
		if name == key || name == secret {
			return Profile{}, errors.New("账户名不能使用 API Key 或 Secret")
		}
	default:
		return Profile{}, errors.New("不支持的交易环境")
	}

	var raw [16]byte
	rand.Read(raw[:])
	p := Profile{ID: "acct-" + hex.EncodeToString(raw[:]), Name: name, Mode: mode, Capital: capital}
	var cred sealed
	if mode != "paper" {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.vault == nil {
			v, err := openVault(r.keyPath, true)
			if err != nil {
				return Profile{}, err
			}
			r.vault = v
		}
		cred = r.vault.encode(p.ID, p.Mode, key, secret)
	}
	_, err := r.db.Exec(`INSERT INTO profiles(id,name,mode,capital,is_default,credentials,key_tag,secret_tag)
		VALUES(?,?,?,?,0,?,?,?)`, p.ID, p.Name, p.Mode, p.Capital, cred.blob, cred.keyTag, cred.secretTag)
	if err != nil {
		return Profile{}, writeError(err)
	}
	return p, nil
}

func (r *Registry) Rename(id, name string) error {
	if !validID.MatchString(id) {
		return errMissing
	}
	name = strings.TrimSpace(name)
	if err := r.checkName(name); err != nil {
		return err
	}
	return updateOne(r.db, "UPDATE profiles SET name=? WHERE id=? AND archived=0", errMissing, name, id)
}

// The caller checks ledger exposure before archiving. Keep the row, ledger
// identity and key uniqueness reservations for future audit and recovery.
func (r *Registry) Archive(id string) error {
	return archive(r.db, id)
}

// ArchiveTx lets the portfolio manager check shared strategy dependencies
// and archive the associated account in the same SQLite transaction.
func (r *Registry) ArchiveTx(tx *sql.Tx, id string) error {
	return archive(tx, id)
}

func archive(db writer, id string) error {
	if !validID.MatchString(id) {
		return errMissing
	}
	return updateOne(db, `UPDATE profiles SET archived=1 WHERE id=? AND archived=0 AND is_default=0
		AND NOT EXISTS(SELECT 1 FROM profile_background b WHERE b.account_id=profiles.id)
		AND id<>(SELECT account_id FROM profile_selection WHERE singleton=1)`,
		errors.New("只能归档未运行的非默认账户"), id)
}

type writer interface {
	Exec(string, ...any) (sql.Result, error)
}

// VerifyIdentity binds one authenticated exchange identity to one ledger.
// Account tests are read-only. Starting a session claims the binding, which
// survives switching, restarts and archival just like the key reservation.
func (r *Registry) VerifyIdentity(id, mode string, uid int64, claim bool) error {
	if uid <= 0 || (mode != "demo" && mode != "live") || !validID.MatchString(id) {
		return errIdentity
	}
	tag := sha256.Sum256([]byte("binance-uid|" + mode + "|" + strconv.FormatInt(uid, 10)))
	tx, err := r.db.Begin()
	if err != nil {
		return errIdentityStore
	}
	defer tx.Rollback()
	if claim {
		_, err = tx.Exec(`INSERT INTO profile_exchange_identities(account_id,fingerprint)
			SELECT id,? FROM profiles WHERE id=? AND mode=? AND archived=0
			ON CONFLICT DO NOTHING`, tag[:], id, mode)
		if err != nil {
			return errIdentityStore
		}
	}
	var allowed bool
	// A dry run can also accept two unbound sides. After a claim, only
	// the exact pair is valid, including when a unique constraint won.
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM profiles WHERE id=? AND mode=? AND archived=0)
		AND (EXISTS(SELECT 1 FROM profile_exchange_identities WHERE account_id=? AND fingerprint=?)
			OR (? AND NOT EXISTS(SELECT 1 FROM profile_exchange_identities WHERE account_id=? OR fingerprint=?)))`,
		id, mode, id, tag[:], !claim, id, tag[:]).Scan(&allowed)
	if err != nil {
		return errIdentityStore
	}
	if !allowed {
		return errIdentity
	}
	if err := tx.Commit(); err != nil {
		return errIdentityStore
	}
	return nil
}

func updateOne(db writer, query string, missing error, args ...any) error {
	res, err := db.Exec(query, args...)
	if err != nil {
		return writeError(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return missing
	}
	return nil
}

func writeError(err error) error {
	switch {
	case strings.Contains(err.Error(), "profiles.name"):
		return errors.New("账户名已被使用")
	case strings.Contains(err.Error(), "profiles.key_tag"), strings.Contains(err.Error(), "profiles.secret_tag"):
		return errDuplicate
	default:
		return errors.New("写入账户数据库失败，请检查存储状态")
	}
}

// Credentials is only for constructing a server-side exchange connection.
// Environment-backed default profiles and paper accounts return an empty pair.
func (r *Registry) Credentials(id string) (string, string, error) {
	if !validID.MatchString(id) {
		return "", "", errMissing
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var mode string
	var def bool
	var s sealed
	err := r.db.QueryRow("SELECT mode,is_default,credentials,key_tag,secret_tag FROM profiles WHERE id=? AND archived=0", id).Scan(&mode, &def, &s.blob, &s.keyTag, &s.secretTag)
	if err != nil {
		return "", "", errMissing
	}
	return r.vault.decode(id, mode, def, s)
}

// CheckCredentials guards against an environment-backed default using a key
// already registered in a custom account, including archived accounts.
func (r *Registry) CheckCredentials(key, secret string) error {
	if key == "" && secret == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.vault == nil {
		return nil
	}
	var used bool
	err := r.db.QueryRow("SELECT EXISTS(SELECT 1 FROM profiles WHERE key_tag=? OR secret_tag=?)", r.vault.tag(key), r.vault.tag(secret)).Scan(&used)
	if err != nil {
		return err
	}
	if used {
		return errDuplicate
	}
	return nil
}

// MatchesDefault also detects an existing imported signed ledger whose operator
// has removed the old API key from the server environment.
func MatchesDefault(portfolio []byte, mode, key string) (bool, error) {
	var old struct {
		Version       int
		Mode, Account string
	}
	if (mode != "live" && mode != "demo") || key == "" || json.Unmarshal(portfolio, &old) != nil || old.Version != 1 || old.Mode != mode {
		return false, errCorrupt
	}
	digest, err := hex.DecodeString(old.Account)
	if err != nil || len(digest) != sha256.Size {
		return false, errCorrupt
	}
	return [sha256.Size]byte(digest) == sha256.Sum256([]byte(mode+"|"+key)), nil
}
