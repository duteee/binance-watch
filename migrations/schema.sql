-- PostgreSQL 建表脚本（与 internal/store 的 JSONL 默认实现字段对齐，
-- 将来替换为 PG 实现时可直接使用；Redis 侧以 bt:latest / bt:snapshots 发布快照）。
CREATE TABLE IF NOT EXISTS orders (
    id            BIGINT PRIMARY KEY,
    symbol        TEXT NOT NULL,
    side          TEXT NOT NULL,
    type          TEXT NOT NULL,
    qty           NUMERIC NOT NULL,
    price         NUMERIC NOT NULL DEFAULT 0,
    filled_qty    NUMERIC NOT NULL DEFAULT 0,
    filled_price  NUMERIC NOT NULL DEFAULT 0,
    status        TEXT NOT NULL,
    mode          TEXT NOT NULL,
    reason        TEXT,
    error         TEXT,
    ts            TIMESTAMPTZ NOT NULL,
    update_ts     TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_orders_symbol_ts ON orders(symbol, ts DESC);

CREATE TABLE IF NOT EXISTS signals (
    id         BIGINT PRIMARY KEY,
    symbol     TEXT NOT NULL,
    type       TEXT NOT NULL,
    side       TEXT NOT NULL,
    price      NUMERIC NOT NULL,
    reason     TEXT,
    change_1m  NUMERIC,
    change_5m  NUMERIC,
    vol_ratio  NUMERIC,
    spread_pct NUMERIC,
    ts         TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_signals_symbol_ts ON signals(symbol, ts DESC);

CREATE TABLE IF NOT EXISTS strategy_config (
    id         SERIAL PRIMARY KEY,
    version    INT NOT NULL,
    payload    JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
