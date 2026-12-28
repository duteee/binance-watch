-- Each journal preserves all records in append order, including partial fills
-- and changes of order status. IDs supplied by exchanges are not globally unique.
CREATE TABLE snapshots (
    account_id TEXT PRIMARY KEY NOT NULL CHECK(length(account_id)>0),
    kind TEXT NOT NULL CHECK(kind IN ('runtime','portfolio')),
    mode TEXT NOT NULL,
    identity TEXT NOT NULL,
    cash REAL NOT NULL,
    body TEXT NOT NULL CHECK(json_valid(body) AND json_type(body)='object'),
    updated_at INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE orders (
    seq INTEGER PRIMARY KEY,
    account_id TEXT NOT NULL,
    body TEXT NOT NULL CHECK(json_valid(body)),
    client_id TEXT GENERATED ALWAYS AS (json_extract(body,'$.clientOrderId')) VIRTUAL,
    symbol TEXT GENERATED ALWAYS AS (json_extract(body,'$.symbol')) VIRTUAL,
    status TEXT GENERATED ALWAYS AS (json_extract(body,'$.status')) VIRTUAL
);
CREATE INDEX orders_recent ON orders(account_id,seq);
CREATE INDEX orders_by_client ON orders(account_id,client_id,seq);
CREATE INDEX orders_by_symbol ON orders(account_id,symbol,seq);

-- Reservations survive the in-memory history limit and are scoped by account.
CREATE TABLE client_orders (
    account_id TEXT NOT NULL,
    client_id TEXT NOT NULL,
    filled_qty REAL NOT NULL DEFAULT 0,
    PRIMARY KEY(account_id,client_id)
) WITHOUT ROWID;
-- Exchange reports contain cumulative amounts. Record only positive increments
-- with an unambiguous client ID, never manufacture legacy execution details.
CREATE TABLE fills (
    order_seq INTEGER PRIMARY KEY REFERENCES orders(seq),
    account_id TEXT NOT NULL,
    client_id TEXT NOT NULL,
    qty REAL NOT NULL CHECK(qty>0),
    cumulative_qty REAL NOT NULL,
    UNIQUE(account_id, client_id, cumulative_qty)
);
CREATE TRIGGER order_fills AFTER INSERT ON orders
WHEN length(NEW.client_id)>0
BEGIN
    INSERT INTO client_orders(account_id,client_id) VALUES(NEW.account_id,NEW.client_id)
        ON CONFLICT DO NOTHING;
    INSERT INTO fills(order_seq,account_id,client_id,qty,cumulative_qty)
        SELECT NEW.seq,NEW.account_id,NEW.client_id,
               json_extract(NEW.body,'$.filledQty')-filled_qty,json_extract(NEW.body,'$.filledQty')
        FROM client_orders WHERE account_id=NEW.account_id AND client_id=NEW.client_id
            AND json_extract(NEW.body,'$.filledQty') > filled_qty;
    UPDATE client_orders SET filled_qty = json_extract(NEW.body,'$.filledQty')
        WHERE account_id=NEW.account_id AND client_id=NEW.client_id
            AND json_extract(NEW.body,'$.filledQty') > filled_qty;
END;

CREATE TABLE signals (
    seq INTEGER PRIMARY KEY,
    account_id TEXT NOT NULL,
    body TEXT NOT NULL CHECK(json_valid(body)),
    strategy_id TEXT GENERATED ALWAYS AS (json_extract(body,'$.strategyId')) VIRTUAL
);
CREATE INDEX signals_recent ON signals(account_id,seq);
CREATE INDEX signals_by_strategy ON signals(account_id,strategy_id,seq);
CREATE TABLE trades (
    seq INTEGER PRIMARY KEY,
    account_id TEXT NOT NULL,
    body TEXT NOT NULL CHECK(json_valid(body)),
    strategy_id TEXT GENERATED ALWAYS AS (json_extract(body,'$.strategyId')) VIRTUAL,
    symbol TEXT GENERATED ALWAYS AS (json_extract(body,'$.symbol')) VIRTUAL,
    net_pnl REAL GENERATED ALWAYS AS (json_extract(body,'$.netPnlUsdt')) VIRTUAL
);
CREATE INDEX trades_recent ON trades(account_id,seq);
CREATE INDEX trades_by_strategy ON trades(account_id,strategy_id,seq);
CREATE INDEX trades_by_symbol ON trades(account_id,symbol,seq);
CREATE TABLE audit (
    seq INTEGER PRIMARY KEY,
    account_id TEXT NOT NULL,
    body TEXT NOT NULL CHECK(json_valid(body))
);
CREATE INDEX audit_recent ON audit(account_id,seq);
CREATE TABLE events (
    seq INTEGER PRIMARY KEY,
    account_id TEXT NOT NULL,
    body TEXT NOT NULL CHECK(json_valid(body))
);
CREATE INDEX events_recent ON events(account_id,seq);

CREATE TABLE ledger_entries (
    seq INTEGER PRIMARY KEY,
    account_id TEXT NOT NULL,
    cash REAL NOT NULL,
    delta REAL, -- NULL for the initial balance (including imported balances).
    client_id TEXT,
    updated_at INTEGER NOT NULL
);
CREATE INDEX ledger_recent ON ledger_entries(account_id,seq);

-- Views share the atomic recovery image rather than a second independent copy.
CREATE VIEW positions AS
    SELECT s.account_id, CASE WHEN s.kind='runtime' THEN p.value ELSE json_extract(p.value,'$.Position') END AS body
    FROM snapshots AS s, json_each(s.body,CASE WHEN s.kind='runtime' THEN '$.positions' ELSE '$.Open' END) AS p;
CREATE VIEW order_intents AS
    SELECT s.account_id, p.key AS client_id, p.value AS body
    FROM snapshots AS s, json_each(s.body,CASE WHEN s.kind='runtime' THEN '$.pending' ELSE '$.Pending' END) AS p;
CREATE VIEW risk_locks AS
    SELECT s.account_id, p.key AS reason, p.value AS message
    FROM snapshots AS s, json_each(s.body,CASE WHEN s.kind='runtime' THEN '$.locks' ELSE '$.Locks' END) AS p;

CREATE TABLE import_sources (
    source TEXT PRIMARY KEY NOT NULL,
    account_id TEXT NOT NULL,
    imported INTEGER NOT NULL,
    rejected INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE import_rejects (
    source TEXT NOT NULL,
    line INTEGER NOT NULL,
    raw BLOB NOT NULL,
    PRIMARY KEY(source,line)
) WITHOUT ROWID;
