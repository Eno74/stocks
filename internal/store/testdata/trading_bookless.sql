-- The trading ledger tables as they were before the book column (the schema of commit 0b5ece4): what
-- store.Open upgrades (store_test.go).
CREATE TABLE IF NOT EXISTS trading_state (
  id         INTEGER PRIMARY KEY CHECK (id = 1),
  mode       TEXT    NOT NULL CHECK (mode IN ('off', 'paper', 'mock', 'live')),
  halt       TEXT    NOT NULL CHECK (halt IN ('active', 'reducing', 'halted')),
  reason     TEXT    NOT NULL,
  changed_at INTEGER NOT NULL,
  changed_by TEXT    NOT NULL CHECK (changed_by IN ('web', 'discord', 'auto'))
) STRICT;

CREATE TABLE IF NOT EXISTS trading_limits (
  sleeve     TEXT    NOT NULL,
  key        TEXT    NOT NULL,
  value      REAL    NOT NULL CHECK (value >= 0),
  changed_at INTEGER NOT NULL,
  PRIMARY KEY (sleeve, key)
) STRICT, WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS trade_signals (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  sleeve      TEXT    NOT NULL CHECK (sleeve <> ''),
  strategy    TEXT    NOT NULL,
  version     INTEGER NOT NULL,
  mode        TEXT    NOT NULL CHECK (mode IN ('paper', 'mock', 'live')),
  as_of       INTEGER NOT NULL,
  symbol      TEXT    NOT NULL,
  target_kind TEXT    NOT NULL CHECK (target_kind IN ('quantity', 'weight')),
  target      REAL    NOT NULL CHECK (target >= 0),
  evidence    TEXT    NOT NULL CHECK (json_valid(evidence)),
  created_at  INTEGER NOT NULL,
  CHECK (target_kind = 'quantity' OR target <= 1)
) STRICT;

CREATE INDEX IF NOT EXISTS trade_signals_created ON trade_signals (created_at);

CREATE TRIGGER IF NOT EXISTS trade_signals_no_update
BEFORE UPDATE ON trade_signals
BEGIN
  SELECT RAISE(ABORT, 'trade signals are append-only');
END;

CREATE TRIGGER IF NOT EXISTS trade_signals_no_delete
BEFORE DELETE ON trade_signals
BEGIN
  SELECT RAISE(ABORT, 'trade signals are append-only');
END;

CREATE TABLE IF NOT EXISTS trade_intents (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  client_order_id TEXT    NOT NULL UNIQUE,
  sleeve          TEXT    NOT NULL CHECK (sleeve <> ''),
  signal_id       INTEGER REFERENCES trade_signals (id),
  broker          TEXT    NOT NULL CHECK (broker IN ('paper', 'kis-mock', 'toss')),
  mode            TEXT    NOT NULL CHECK (mode IN ('paper', 'mock', 'live')),
  symbol          TEXT    NOT NULL,
  market          TEXT    NOT NULL CHECK (market IN ('KR', 'US')),
  currency        TEXT    NOT NULL CHECK (currency IN ('KRW', 'USD')),
  side            TEXT    NOT NULL CHECK (side IN ('buy', 'sell')),
  order_type      TEXT    NOT NULL CHECK (order_type IN ('limit', 'market')),
  quantity        REAL    NOT NULL CHECK (quantity > 0),
  limit_price     REAL    CHECK (limit_price > 0),
  expected_amount REAL    NOT NULL CHECK (expected_amount >= 0),
  risk_passed     INTEGER NOT NULL CHECK (risk_passed IN (0, 1)),
  risk            TEXT    NOT NULL CHECK (json_valid(risk)),
  state           TEXT    NOT NULL CHECK (state IN ('submitting', 'accepted', 'partially_filled', 'filled',
                                                    'canceled', 'rejected', 'unknown', 'stuck')),
  broker_order_id TEXT,
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL,
  CHECK ((order_type = 'limit') = (limit_price IS NOT NULL)),
  CHECK ((market = 'KR') = (currency = 'KRW')),
  CHECK (broker = CASE mode WHEN 'paper' THEN 'paper' WHEN 'mock' THEN 'kis-mock' ELSE 'toss' END),
  CHECK (risk_passed = 1 OR (state = 'rejected' AND broker_order_id IS NULL))
) STRICT;

CREATE UNIQUE INDEX IF NOT EXISTS trade_intents_in_flight ON trade_intents (broker, symbol)
  WHERE state IN ('submitting', 'accepted', 'partially_filled', 'unknown', 'stuck');
CREATE INDEX IF NOT EXISTS trade_intents_created ON trade_intents (created_at);

CREATE TRIGGER IF NOT EXISTS trade_intents_terms_fixed
BEFORE UPDATE OF id, client_order_id, sleeve, signal_id, broker, mode, symbol, market, currency, side,
  order_type, quantity, limit_price, expected_amount, risk_passed, risk, created_at
ON trade_intents
BEGIN
  SELECT RAISE(ABORT, 'trade intent terms are fixed');
END;

CREATE TRIGGER IF NOT EXISTS trade_intents_final
BEFORE UPDATE ON trade_intents WHEN OLD.state IN ('filled', 'canceled', 'rejected')
BEGIN
  SELECT RAISE(ABORT, 'a filled, canceled or rejected trade intent is final');
END;

CREATE TRIGGER IF NOT EXISTS trade_intents_resubmit
BEFORE UPDATE OF state ON trade_intents WHEN NEW.state = 'submitting' AND OLD.state <> 'submitting'
BEGIN
  SELECT RAISE(ABORT, 'a trade intent never returns to submitting');
END;

CREATE TRIGGER IF NOT EXISTS trade_intents_broker_order_id_fixed
BEFORE UPDATE OF broker_order_id ON trade_intents
WHEN OLD.broker_order_id IS NOT NULL AND NEW.broker_order_id IS NOT OLD.broker_order_id
BEGIN
  SELECT RAISE(ABORT, 'a trade intent''s broker order id is fixed');
END;

CREATE TRIGGER IF NOT EXISTS trade_intents_no_delete
BEFORE DELETE ON trade_intents
BEGIN
  SELECT RAISE(ABORT, 'trade intents are never deleted');
END;

CREATE TABLE IF NOT EXISTS trade_order_events (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  intent_id       INTEGER NOT NULL REFERENCES trade_intents (id),
  sleeve          TEXT    NOT NULL,
  at              INTEGER NOT NULL,
  kind            TEXT    NOT NULL CHECK (kind IN ('sent', 'accepted', 'partially_filled', 'filled', 'rejected',
                                                   'canceled', 'unknown', 'stuck', 'reconciled')),
  filled_quantity REAL    CHECK (filled_quantity >= 0),
  avg_price       REAL    CHECK (avg_price > 0),
  broker_order_id TEXT,
  request_id      TEXT,
  error_code      TEXT,
  fx              REAL    CHECK (fx > 0),
  CHECK (kind NOT IN ('partially_filled', 'filled') OR filled_quantity > 0),
  CHECK ((coalesce(filled_quantity, 0) > 0) = (avg_price IS NOT NULL)),
  CHECK ((coalesce(filled_quantity, 0) > 0) = (fx IS NOT NULL))
) STRICT;

CREATE INDEX IF NOT EXISTS trade_order_events_intent ON trade_order_events (intent_id, id);

CREATE TRIGGER IF NOT EXISTS trade_order_events_sleeve
BEFORE INSERT ON trade_order_events
WHEN NEW.sleeve IS NOT (SELECT sleeve FROM trade_intents WHERE id = NEW.intent_id)
BEGIN
  SELECT RAISE(ABORT, 'an order event''s sleeve is its intent''s');
END;

CREATE TRIGGER IF NOT EXISTS trade_order_events_no_update
BEFORE UPDATE ON trade_order_events
BEGIN
  SELECT RAISE(ABORT, 'trade order events are append-only');
END;

CREATE TRIGGER IF NOT EXISTS trade_order_events_no_delete
BEFORE DELETE ON trade_order_events
BEGIN
  SELECT RAISE(ABORT, 'trade order events are append-only');
END;

CREATE TABLE IF NOT EXISTS trade_positions_daily (
  date      TEXT NOT NULL,
  broker    TEXT NOT NULL CHECK (broker IN ('paper', 'kis-mock', 'toss')),
  sleeve    TEXT NOT NULL CHECK (sleeve <> ''),
  symbol    TEXT NOT NULL,
  currency  TEXT NOT NULL CHECK (currency IN ('KRW', 'USD')),
  quantity  REAL NOT NULL CHECK (quantity > 0),
  avg_price REAL NOT NULL CHECK (avg_price > 0),
  cost      REAL NOT NULL CHECK (cost > 0),
  close     REAL NOT NULL CHECK (close > 0),
  fx        REAL NOT NULL CHECK (fx > 0),
  PRIMARY KEY (date, broker, sleeve, symbol)
) STRICT, WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS trade_pnl_daily (
  date       TEXT NOT NULL,
  broker     TEXT NOT NULL CHECK (broker IN ('paper', 'kis-mock', 'toss')),
  sleeve     TEXT NOT NULL CHECK (sleeve <> ''),
  realized   REAL NOT NULL,
  unrealized REAL NOT NULL,
  fees       REAL NOT NULL CHECK (fees >= 0),
  taxes      REAL NOT NULL CHECK (taxes >= 0),
  capital    REAL NOT NULL CHECK (capital > 0),
  PRIMARY KEY (date, broker, sleeve)
) STRICT, WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS trading_audit (
  id      INTEGER PRIMARY KEY AUTOINCREMENT,
  at      INTEGER NOT NULL,
  actor   TEXT    NOT NULL CHECK (actor IN ('web', 'discord', 'auto')),
  action  TEXT    NOT NULL CHECK (action IN ('mode', 'limit', 'halt', 'reduce', 'resume', 'release')),
  user_id INTEGER,
  session BLOB    CHECK (length(session) = 32),
  detail  TEXT    NOT NULL CHECK (json_valid(detail)),
  CHECK ((actor = 'web') = (user_id IS NOT NULL AND session IS NOT NULL))
) STRICT;

CREATE TRIGGER IF NOT EXISTS trading_audit_no_update
BEFORE UPDATE ON trading_audit
BEGIN
  SELECT RAISE(ABORT, 'the trading audit is append-only');
END;

CREATE TRIGGER IF NOT EXISTS trading_audit_no_delete
BEFORE DELETE ON trading_audit
BEGIN
  SELECT RAISE(ABORT, 'the trading audit is append-only');
END;

CREATE TABLE IF NOT EXISTS trade_decision_configs (
  hash       TEXT    NOT NULL PRIMARY KEY,
  config     TEXT    NOT NULL CHECK (json_valid(config)),
  env_hash   TEXT    NOT NULL,
  code       INTEGER NOT NULL,
  created_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS trade_decision_inputs (
  hash       TEXT    NOT NULL PRIMARY KEY,
  inputs     TEXT    NOT NULL CHECK (json_valid(inputs)),
  bytes      INTEGER NOT NULL,
  created_at INTEGER NOT NULL
) STRICT;

CREATE TABLE IF NOT EXISTS trade_decisions (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  at            INTEGER NOT NULL,
  now           INTEGER NOT NULL,
  broker        TEXT    NOT NULL CHECK (broker IN ('paper', 'kis-mock', 'toss')),
  mode          TEXT    NOT NULL CHECK (mode IN ('paper', 'mock', 'live')),
  sleeve        TEXT    NOT NULL CHECK (sleeve <> ''),
  strategy      TEXT    NOT NULL,
  version       INTEGER NOT NULL,
  config        TEXT    NOT NULL REFERENCES trade_decision_configs (hash),
  inputs        TEXT    NOT NULL REFERENCES trade_decision_inputs (hash),
  multiplier    REAL    NOT NULL CHECK (multiplier >= 0.5 AND multiplier <= 1),
  adjust_source TEXT    NOT NULL,
  intents       INTEGER NOT NULL CHECK (intents >= 0),
  snapshot      TEXT    NOT NULL CHECK (json_valid(snapshot)),
  output        TEXT    NOT NULL CHECK (json_valid(output)),
  bytes         INTEGER NOT NULL,
  CHECK (now <= at),
  CHECK (broker = CASE mode WHEN 'paper' THEN 'paper' WHEN 'mock' THEN 'kis-mock' ELSE 'toss' END)
) STRICT;

CREATE INDEX IF NOT EXISTS trade_decisions_at ON trade_decisions (at, bytes);
CREATE INDEX IF NOT EXISTS trade_decisions_check ON trade_decisions (broker, now);
CREATE INDEX IF NOT EXISTS trade_decisions_sleeve ON trade_decisions (broker, sleeve, adjust_source);
CREATE INDEX IF NOT EXISTS trade_decisions_inputs ON trade_decisions (inputs);

CREATE TRIGGER IF NOT EXISTS trade_decisions_no_update
BEFORE UPDATE ON trade_decisions
BEGIN
  SELECT RAISE(ABORT, 'decision records are never updated');
END;

CREATE TABLE IF NOT EXISTS paper_orders (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  client_order_id TEXT    NOT NULL UNIQUE,
  symbol          TEXT    NOT NULL,
  market          TEXT    NOT NULL CHECK (market IN ('KR', 'US')),
  currency        TEXT    NOT NULL CHECK (currency IN ('KRW', 'USD')),
  side            TEXT    NOT NULL CHECK (side IN ('buy', 'sell')),
  order_type      TEXT    NOT NULL CHECK (order_type IN ('limit', 'market')),
  quantity        REAL    NOT NULL CHECK (quantity > 0),
  limit_price     REAL    CHECK (limit_price > 0),
  state           TEXT    NOT NULL CHECK (state IN ('open', 'filled', 'canceled')),
  avg_price       REAL    CHECK (avg_price > 0),
  filled_at       INTEGER,
  created_at      INTEGER NOT NULL,
  CHECK ((order_type = 'limit') = (limit_price IS NOT NULL)),
  CHECK ((market = 'KR') = (currency = 'KRW')),
  CHECK ((state = 'filled') = (avg_price IS NOT NULL AND filled_at IS NOT NULL))
) STRICT;

CREATE INDEX IF NOT EXISTS paper_orders_open ON paper_orders (state) WHERE state = 'open';
