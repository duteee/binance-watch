package strategyx

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
)

// A strategy version is immutable and never reused by SQLiteStore, even after
// deletion. Switching off and back on starts a fresh run of that same version.
// The account always comes from the store, never from a caller-supplied key.
type MemoryKey struct {
	StrategyID, Universe, Symbol string
	Version                      int
	Revision                     int64
}

// Only durable decisions belong here. Open quantities, pending orders and
// fills are reconstructed from the ledger. Event samples must warm up again.
type MemoryCheckpoint struct {
	Memory    WorkflowMemory   `json:"memory"`
	EntryID   string           `json:"entryId,omitempty"`
	LastBar   int64            `json:"lastBar,omitempty"`
	LastClose int64            `json:"lastClose,omitempty"`
	Cooldowns map[string]int64 `json:"cooldowns,omitempty"` // rule ID -> signal time in milliseconds
}

func (c MemoryCheckpoint) Equal(other MemoryCheckpoint) bool {
	return c.Memory == other.Memory && c.EntryID == other.EntryID && c.LastBar == other.LastBar &&
		c.LastClose == other.LastClose && maps.Equal(c.Cooldowns, other.Cooldowns)
}

// Never let a live session mutate the snapshot already queued for SQLite.
func (s *State) Checkpoint(entryID string, bar, closeAt int64) MemoryCheckpoint {
	return MemoryCheckpoint{Memory: s.Memory, EntryID: entryID, LastBar: bar, LastClose: closeAt, Cooldowns: maps.Clone(s.signalMS)}
}

func (s *State) RestoreCheckpoint(c MemoryCheckpoint, def *Strategy) error {
	if c.LastBar < 0 || c.LastClose < 0 {
		return fmt.Errorf("策略收盘时间无效")
	}
	for id, ms := range c.Cooldowns {
		if id == "" || ms <= 0 {
			return fmt.Errorf("策略冷却记录无效")
		}
	}
	if err := s.RestoreMemory(c.Memory, def); err != nil {
		return err
	}
	s.signalMS = maps.Clone(c.Cooldowns)
	return nil
}

const memorySchema = `CREATE TABLE IF NOT EXISTS strategy_memory (
	account_id TEXT NOT NULL,
	strategy_id TEXT NOT NULL,
	version INTEGER NOT NULL,
	switch_revision INTEGER NOT NULL,
	universe TEXT NOT NULL,
	symbol TEXT NOT NULL,
	body TEXT NOT NULL CHECK(json_valid(body) AND json_type(body)='object'),
	PRIMARY KEY (account_id,strategy_id,version,switch_revision,universe,symbol),
	FOREIGN KEY(strategy_id,version) REFERENCES strategy_versions(strategy_id,version)
) WITHOUT ROWID`

func (s *SQLiteStore) LoadStrategyMemory() (map[MemoryKey]MemoryCheckpoint, error) {
	rows, err := s.db.Query(`SELECT m.strategy_id,m.version,m.switch_revision,m.universe,m.symbol,m.body
		FROM strategy_memory m
		JOIN strategy_instances i USING(account_id,strategy_id,version,switch_revision)
		JOIN strategies h ON h.id=m.strategy_id AND h.version=m.version
		WHERE m.account_id=? AND h.deleted=0 AND i.enabled=1`, s.accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[MemoryKey]MemoryCheckpoint)
	for rows.Next() {
		var key MemoryKey
		var checkpoint MemoryCheckpoint
		var raw []byte
		if err := rows.Scan(&key.StrategyID, &key.Version, &key.Revision, &key.Universe, &key.Symbol, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &checkpoint); err != nil {
			return nil, fmt.Errorf("策略 %s %s 状态读取失败: %w", key.StrategyID, key.Symbol, err)
		}
		out[key] = checkpoint
	}
	return out, rows.Err()
}

// SaveStrategyMemory is called by a single background writer per account.
// A delayed batch from a retired switch/version cannot replace the new state.
func (s *SQLiteStore) SaveStrategyMemory(ctx context.Context, updates map[MemoryKey]MemoryCheckpoint) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO strategy_memory
		SELECT i.account_id,i.strategy_id,i.version,i.switch_revision,?,?,?
		FROM strategy_instances i JOIN strategies h ON h.id=i.strategy_id AND h.version=i.version
		WHERE i.account_id=? AND i.strategy_id=? AND i.version=? AND i.switch_revision=?
		AND i.enabled=1 AND h.deleted=0
		ON CONFLICT DO UPDATE SET body=excluded.body`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for k, checkpoint := range updates {
		raw, err := json.Marshal(checkpoint)
		if err != nil {
			return err
		}
		if _, err = stmt.ExecContext(ctx, k.Universe, k.Symbol, string(raw), s.accountID, k.StrategyID, k.Version, k.Revision); err != nil {
			return err
		}
	}
	return tx.Commit()
}
