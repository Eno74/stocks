-- SQLite schema of the stocks service, embedded and applied at startup (CREATE IF NOT EXISTS).
-- Spec: docs/data-model.md. Timestamps are Unix milliseconds (UTC) unless a column says otherwise.
-- Per-account tables carry user_id (stock_watchlist, stock_grades, stock_grade_builds,
-- stock_grade_archive, stock_theses, stock_price_alerts, stock_alert_settings); discord_summaries,
-- discord_summary_theses, discord_thesis_alerts, discord_filing_alerts and discord_news_alerts record
-- what the owner's Discord messages said; every other table is market data shared by all accounts.

CREATE TABLE IF NOT EXISTS users (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  google_sub TEXT    NOT NULL UNIQUE,
  email      TEXT    NOT NULL,
  created_at INTEGER NOT NULL
) STRICT;

-- token_hash: SHA-256 of the session cookie value. The cookie itself is not stored.
-- created_at caps renewal: a session never lives past created_at + 90 days.
CREATE TABLE IF NOT EXISTS sessions (
  token_hash BLOB    PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  expires_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE INDEX IF NOT EXISTS sessions_user ON sessions (user_id);

-- Stock watchlist of an account; position is the display order and the whole list is replaced on save.
CREATE TABLE IF NOT EXISTS stock_watchlist (
  user_id  INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  position INTEGER NOT NULL,
  symbol   TEXT    NOT NULL,
  PRIMARY KEY (user_id, position),
  UNIQUE (user_id, symbol)
) STRICT;

-- Investment theses of an account (stock_theses.go). The terms are fixed when written: start_price is the
-- Toss quote then (start_at, Unix ms) and start_date its market-local date; direction 'up' needs
-- target_price above it, 'down' below. Only note changes afterwards (updated_at). status moves once from
-- 'open' to 'achieved' or 'expired' (judged on the stored daily closes after start_date up to deadline;
-- resolved_date and resolved_price are the deciding close on the start price's basis, both NULL for an
-- expiry without a trading day in the window) or to 'canceled' (canceled_at). anchor_date and anchor_close
-- are the stored close the first judgement recorded (the newest it saw; before the splits came in, the newest
-- on or before start_date); with the stored splits (stock_splits) between start_date and anchor_date they
-- bring later re-adjusted closes back to the start price's basis.
-- Rows are never deleted but with their account.
CREATE TABLE IF NOT EXISTS stock_theses (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id        INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  symbol         TEXT    NOT NULL,
  name           TEXT    NOT NULL,
  currency       TEXT    NOT NULL CHECK (currency IN ('KRW', 'USD')),
  direction      TEXT    NOT NULL CHECK (direction IN ('up', 'down')),
  start_price    REAL    NOT NULL CHECK (start_price > 0),
  start_date     TEXT    NOT NULL,
  start_at       INTEGER NOT NULL,
  target_price   REAL    NOT NULL CHECK (target_price > 0),
  deadline       TEXT    NOT NULL CHECK (deadline > start_date),
  note           TEXT    NOT NULL,
  created_at     INTEGER NOT NULL,
  updated_at     INTEGER NOT NULL,
  status         TEXT    NOT NULL CHECK (status IN ('open', 'achieved', 'expired', 'canceled')),
  resolved_date  TEXT,
  resolved_price REAL,
  canceled_at    INTEGER,
  anchor_date    TEXT,
  anchor_close   REAL,
  CHECK ((direction = 'up') = (target_price > start_price))
) STRICT;

CREATE INDEX IF NOT EXISTS stock_theses_user ON stock_theses (user_id, created_at);
CREATE INDEX IF NOT EXISTS stock_theses_open ON stock_theses (status) WHERE status = 'open';

-- The terms of a thesis never change, and a resolved or canceled thesis stays so.
CREATE TRIGGER IF NOT EXISTS stock_theses_terms_fixed
BEFORE UPDATE OF user_id, symbol, name, currency, direction, start_price, start_date, start_at, target_price, deadline, created_at
ON stock_theses
BEGIN
  SELECT RAISE(ABORT, 'stock thesis terms are fixed');
END;

CREATE TRIGGER IF NOT EXISTS stock_theses_final
BEFORE UPDATE OF status ON stock_theses WHEN OLD.status <> 'open'
BEGIN
  SELECT RAISE(ABORT, 'a resolved or canceled stock thesis is final');
END;

-- Daily candles collected after each market close (stock_history.go), shared by every account. kind 'stock': a Toss
-- symbol any stocks account watches; kind 'index': KOSPI or KOSDAQ (Toss), SPX, COMP or DJI (KIS).
-- date: market-local 'YYYY-MM-DD'. Prices are the upstream's adjusted prices; a series whose newest stored close
-- stops matching the upstream is replaced whole.
CREATE TABLE IF NOT EXISTS stock_daily_candles (
  kind   TEXT NOT NULL CHECK (kind IN ('stock', 'index')),
  symbol TEXT NOT NULL,
  date   TEXT NOT NULL,
  open   REAL NOT NULL,
  high   REAL NOT NULL,
  low    REAL NOT NULL,
  close  REAL NOT NULL,
  volume REAL NOT NULL,
  PRIMARY KEY (kind, symbol, date)
) STRICT, WITHOUT ROWID;

-- Daily history from Yahoo Finance (stock_history_yahoo.go), a secondary source: Toss stays the source of
-- current prices and of stock_daily_candles. Symbols: every stocks account's watchlist and the symbols of
-- open theses, in our (Toss) form. date: market-local 'YYYY-MM-DD', back to 20 years. close is adjusted for
-- splits, adj_close for splits and dividends; a symbol whose newest stored bar stops matching Yahoo is
-- replaced whole, with its splits and dividends. Rows of symbols no longer collected are pruned.
CREATE TABLE IF NOT EXISTS stock_yahoo_candles (
  symbol    TEXT NOT NULL,
  date      TEXT NOT NULL,
  open      REAL NOT NULL,
  high      REAL NOT NULL,
  low       REAL NOT NULL,
  close     REAL NOT NULL,
  adj_close REAL NOT NULL,
  volume    REAL NOT NULL,
  PRIMARY KEY (symbol, date)
) STRICT, WITHOUT ROWID;

-- Splits and reverse splits Yahoo reports for the symbols of stock_yahoo_candles: date is the market-local
-- ex-date, the first trading day on the new shares, when denominator shares became numerator shares. The
-- theses read them to keep a first judgement on the start price's basis (stock_theses.go).
CREATE TABLE IF NOT EXISTS stock_splits (
  symbol      TEXT NOT NULL,
  date        TEXT NOT NULL,
  numerator   REAL NOT NULL CHECK (numerator > 0),
  denominator REAL NOT NULL CHECK (denominator > 0),
  PRIMARY KEY (symbol, date)
) STRICT, WITHOUT ROWID;

-- Cash dividends Yahoo reports for the symbols of stock_yahoo_candles: amount per share in the symbol's
-- currency on its ex-date (market-local), adjusted by Yahoo for later splits.
CREATE TABLE IF NOT EXISTS stock_dividends (
  symbol TEXT NOT NULL,
  date   TEXT NOT NULL,
  amount REAL NOT NULL CHECK (amount > 0),
  PRIMARY KEY (symbol, date)
) STRICT, WITHOUT ROWID;

-- Last successful fetch of one stock-event source (stock_events.go) for one key: a tracked symbol, or
-- '*' for a whole-market call (Alpha Vantage earnings calendar). events: JSON StockEvent[] of that fetch.
-- fetched_at: Unix seconds; it decides staleness and counts Alpha Vantage calls against the daily limit.
CREATE TABLE IF NOT EXISTS stock_event_fetches (
  source     TEXT    NOT NULL,
  key        TEXT    NOT NULL,
  fetched_at INTEGER NOT NULL,
  events     TEXT    NOT NULL,
  PRIMARY KEY (source, key)
) STRICT, WITHOUT ROWID;

-- Last successful fetch of one symbol's disclosure timeline (stock_disclosures.go): DART for domestic
-- symbols, EDGAR for US ones, asked by any session that opens the symbol and by the filing alerts for the
-- watchlist. items: JSON StockDisclosure[] (filings of the last three years and projected releases).
-- filer: 0 when the source lists no company under the symbol. fetched_at: Unix seconds; rows not fetched
-- for 60 days are pruned.
CREATE TABLE IF NOT EXISTS stock_disclosure_fetches (
  symbol     TEXT    NOT NULL PRIMARY KEY,
  fetched_at INTEGER NOT NULL,
  filer      INTEGER NOT NULL,
  items      TEXT    NOT NULL
) STRICT, WITHOUT ROWID;

-- Insider and major-holder trades of watchlist symbols (stock_insiders.go): SEC Form 4 for US symbols,
-- DART 임원ㆍ주요주주 소유상황보고서 (elestock) and 대량보유상황보고서 (majorstock) for domestic ones.
-- One fetch row per symbol: fetched_at Unix seconds of the last listing, filer 0 when the source lists no
-- company under the symbol, pending the filings of the window not read yet. Rows not fetched for 60 days
-- are pruned with their filings and trades.
CREATE TABLE IF NOT EXISTS stock_insider_fetches (
  symbol     TEXT    NOT NULL PRIMARY KEY,
  fetched_at INTEGER NOT NULL,
  filer      INTEGER NOT NULL,
  pending    INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

-- Every filing read, so that it is not read again. id: EDGAR accession number or DART rcept_no. form: '4',
-- 'elestock' or 'majorstock'. filed: YYYY-MM-DD; filings filed more than 400 days ago are pruned.
-- url: the filing's page on sec.gov or the DART viewer. read_at: Unix seconds.
CREATE TABLE IF NOT EXISTS stock_insider_filings (
  symbol  TEXT    NOT NULL REFERENCES stock_insider_fetches (symbol) ON DELETE CASCADE,
  id      TEXT    NOT NULL,
  form    TEXT    NOT NULL CHECK (form IN ('4', 'elestock', 'majorstock')),
  filed   TEXT    NOT NULL,
  url     TEXT    NOT NULL,
  read_at INTEGER NOT NULL,
  PRIMARY KEY (symbol, id)
) STRICT, WITHOUT ROWID;

-- The trades of a filing, in its order (seq). date: trade date YYYY-MM-DD. side: 'buy' (acquired) or
-- 'sell' (disposed). code: Form 4 transaction code or DART 보고사유 without its sign; '' for a DART filing
-- without a detail table (the list's net change on the filing date). open_market: 1 for Form 4 P/S and DART
-- 장내매수/장내매도. shares > 0; price per share in the stock's currency and owned_after (holdings after the
-- trade) are NULL when the filing gives none. plan: 1 when the Form 4 marks a Rule 10b5-1 plan.
CREATE TABLE IF NOT EXISTS stock_insider_trades (
  symbol      TEXT    NOT NULL,
  filing_id   TEXT    NOT NULL,
  seq         INTEGER NOT NULL,
  date        TEXT    NOT NULL,
  name        TEXT    NOT NULL,
  role        TEXT    NOT NULL,
  side        TEXT    NOT NULL CHECK (side IN ('buy', 'sell')),
  code        TEXT    NOT NULL,
  open_market INTEGER NOT NULL,
  shares      REAL    NOT NULL,
  price       REAL,
  owned_after REAL,
  plan        INTEGER NOT NULL,
  PRIMARY KEY (symbol, filing_id, seq),
  FOREIGN KEY (symbol, filing_id) REFERENCES stock_insider_filings (symbol, id) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;

-- SEC 13F holdings of the followed investment managers (stock_institutions.go, STOCKS_13F_MANAGERS). One
-- row per manager CIK: name as SEC lists it, fetched_at Unix seconds of the last listing, pending the filings
-- of the kept quarters not read yet. Managers no longer followed are pruned with their filings.
CREATE TABLE IF NOT EXISTS stock_13f_managers (
  cik        INTEGER NOT NULL PRIMARY KEY,
  name       TEXT    NOT NULL,
  fetched_at INTEGER NOT NULL,
  pending    INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

-- Every 13F-HR and 13F-HR/A read, so that it is not read again: the last four reported quarters are kept.
-- period: the quarter end it reports (YYYY-MM-DD), filed: its filing date. kind: 'original' (13F-HR),
-- 'restatement' or 'new' (an amendment that replaces the positions or adds holdings), 'notice' (an amendment
-- without positions), 'unreadable' (no information table could be read). url: the filing index on sec.gov.
CREATE TABLE IF NOT EXISTS stock_13f_filings (
  cik       INTEGER NOT NULL REFERENCES stock_13f_managers (cik) ON DELETE CASCADE,
  accession TEXT    NOT NULL,
  period    TEXT    NOT NULL,
  filed     TEXT    NOT NULL,
  kind      TEXT    NOT NULL CHECK (kind IN ('original', 'restatement', 'new', 'notice', 'unreadable')),
  url       TEXT    NOT NULL,
  read_at   INTEGER NOT NULL,
  PRIMARY KEY (cik, accession)
) STRICT, WITHOUT ROWID;

-- The positions of a filing: its information table's rows of one CUSIP and option side ('' shares,
-- 'put', 'call') summed. value in dollars (filings before 2023-01-03 reported thousands, stored multiplied);
-- shares the share count or principal amount (share_type 'SH' or 'PRN').
CREATE TABLE IF NOT EXISTS stock_13f_holdings (
  cik        INTEGER NOT NULL,
  accession  TEXT    NOT NULL,
  cusip      TEXT    NOT NULL,
  put_call   TEXT    NOT NULL CHECK (put_call IN ('', 'put', 'call')),
  issuer     TEXT    NOT NULL,
  class      TEXT    NOT NULL,
  value      REAL    NOT NULL,
  shares     REAL    NOT NULL,
  share_type TEXT    NOT NULL CHECK (share_type IN ('SH', 'PRN')),
  PRIMARY KEY (cik, accession, cusip, put_call),
  FOREIGN KEY (cik, accession) REFERENCES stock_13f_filings (cik, accession) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;

-- Quarterly EPS of US watchlist symbols for the earnings surprise card (stock_earnings_surprise.go), replaced
-- per symbol and source at each fetch; the fetches are recorded in stock_event_fetches ('alphavantage-earnings',
-- 'edgar-eps'), and rows whose fetch record was pruned are deleted. source 'alphavantage': Alpha Vantage
-- EARNINGS, period_end its fiscalDateEnding, date the report date, timing 'pre' or 'post', estimate the mean
-- analyst EPS estimate, eps the EPS it records as reported (usually adjusted). source 'edgar': GAAP diluted
-- (else basic) EPS of the fiscal quarter from XBRL on the share basis of the fetch (later splits applied),
-- period_end the quarter's end, date the filing date, derived 1 for a fourth quarter computed as the fiscal
-- year less the first nine months; estimate and timing NULL.
CREATE TABLE IF NOT EXISTS stock_quarterly_eps (
  symbol     TEXT    NOT NULL,
  source     TEXT    NOT NULL CHECK (source IN ('alphavantage', 'edgar')),
  period_end TEXT    NOT NULL,
  date       TEXT,
  timing     TEXT    CHECK (timing IN ('pre', 'post')),
  estimate   REAL,
  eps        REAL,
  derived    INTEGER NOT NULL,
  PRIMARY KEY (symbol, source, period_end)
) STRICT, WITHOUT ROWID;

-- Fiscal quarters of watchlist symbols behind the multiple valuation bands (stock_valuation.go), replaced per
-- symbol at each fetch; the fetches are recorded in stock_event_fetches ('edgar-valuation', 'dart-valuation'),
-- and rows whose fetch record was pruned are deleted. source 'edgar' (US, XBRL company facts) or 'dart'
-- (domestic periodic reports). period_end: the quarter's end; filed: the date its figures became public;
-- basis: the date whose share count eps and shares are on. revenue, operating_income, depreciation
-- (depreciation and amortization), net_income (owners of the parent) and eps cover the trailing twelve
-- months; equity (owners of the parent), cash, debt (interest-bearing) and shares (US diluted weighted
-- average, domestic outstanding) are at the quarter end. Amounts in the symbol's currency; NULL: not found.
CREATE TABLE IF NOT EXISTS stock_valuation_periods (
  symbol           TEXT NOT NULL,
  period_end       TEXT NOT NULL,
  source           TEXT NOT NULL CHECK (source IN ('edgar', 'dart')),
  filed            TEXT NOT NULL,
  basis            TEXT NOT NULL,
  revenue          REAL,
  operating_income REAL,
  depreciation     REAL,
  net_income       REAL,
  eps              REAL,
  equity           REAL,
  cash             REAL,
  debt             REAL,
  shares           REAL,
  PRIMARY KEY (symbol, period_end)
) STRICT, WITHOUT ROWID;

-- Last successful fetch of one FRED series for the market weather (market_weather.go), shared by every
-- account. series: 'T10Y2Y', 'BAMLH0A0HYM2', 'VIXCLS' or 'DGS10'. observations: JSON MarketPoint[] of the
-- fetched window (about 400 days), oldest first. fetched_at: Unix seconds.
CREATE TABLE IF NOT EXISTS market_series (
  series       TEXT    NOT NULL PRIMARY KEY,
  fetched_at   INTEGER NOT NULL,
  observations TEXT    NOT NULL
) STRICT, WITHOUT ROWID;

-- Daily broker consensus of a tracked stock (stock_consensus.go), one row per Seoul date, not per account.
-- source: the provider that answered ('kis', ...); changes only compare snapshots of the same source.
-- opinion: the consensus investment opinion; target_price: the mean broker target in the stock's currency;
-- eps_12m: the 12-month forward EPS estimate. NULL: the source has no value.
CREATE TABLE IF NOT EXISTS stock_consensus (
  symbol       TEXT NOT NULL,
  date         TEXT NOT NULL,
  source       TEXT NOT NULL,
  opinion      TEXT CHECK (opinion IN ('strong-sell', 'sell', 'hold', 'buy', 'strong-buy')),
  target_price REAL,
  eps_12m      REAL,
  PRIMARY KEY (symbol, date)
) STRICT, WITHOUT ROWID;

-- The broker opinions and target prices behind a stock_consensus row.
CREATE TABLE IF NOT EXISTS stock_consensus_brokers (
  symbol       TEXT NOT NULL,
  date         TEXT NOT NULL,
  broker       TEXT NOT NULL,
  opinion      TEXT CHECK (opinion IN ('strong-sell', 'sell', 'hold', 'buy', 'strong-buy')),
  target_price REAL,
  report_date  TEXT, -- YYYY-MM-DD of the broker report the row comes from; NULL for rows stored before it
  PRIMARY KEY (symbol, date, broker),
  FOREIGN KEY (symbol, date) REFERENCES stock_consensus (symbol, date) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;

-- Changes found when a snapshot is stored, against the previous snapshot of the same symbol and source.
-- broker '': the consensus row. field 'opinion' fills the *_opinion columns, 'target' and 'eps' the *_value ones.
CREATE TABLE IF NOT EXISTS stock_consensus_changes (
  symbol       TEXT NOT NULL,
  date         TEXT NOT NULL,
  broker       TEXT NOT NULL,
  field        TEXT NOT NULL CHECK (field IN ('opinion', 'target', 'eps')),
  direction    TEXT NOT NULL CHECK (direction IN ('up', 'down')),
  from_opinion TEXT,
  to_opinion   TEXT,
  from_value   REAL,
  to_value     REAL,
  PRIMARY KEY (symbol, date, broker, field),
  FOREIGN KEY (symbol, date) REFERENCES stock_consensus (symbol, date) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;

-- Daily grade of one account's tracked stock (stock_grades.go), written after each candle collection for the
-- symbol's trading days not stored yet; stored rows are only rewritten by a rebuild (stock_grade_builds). Per
-- account: the peers are that account's own watchlist (with the grade universe of the
-- market when it has fewer than 10). date: the symbol's market-local trading day. grade: +2 favorable .. -2
-- (grade model 6; the check keeps the +3 .. -3 of earlier models, whose tables are not rewritten). score:
-- 0..1 rank of the graded factors' mean, 1 best. basis 'peers': ranked among count tracked symbols (rank 1
-- best); 'universe': among count stocks of the grade universe and the account's symbols of the market;
-- 'history': against count days of the symbol's own past year (rank NULL). factors: JSON GradeFactor[].
-- Rows are derived data.
CREATE TABLE IF NOT EXISTS stock_grades (
  user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  symbol  TEXT    NOT NULL,
  date    TEXT    NOT NULL,
  grade   INTEGER NOT NULL CHECK (grade BETWEEN -3 AND 3),
  score   REAL    NOT NULL CHECK (score BETWEEN 0 AND 1),
  basis   TEXT    NOT NULL CHECK (basis IN ('peers', 'history', 'universe')),
  rank    INTEGER,
  count   INTEGER NOT NULL,
  factors TEXT    NOT NULL,
  PRIMARY KEY (user_id, symbol, date)
) STRICT, WITHOUT ROWID;

-- Grade build of one account (stock_grades.go): the grade model version and, as a JSON object of tracked
-- symbol -> factor sources ('consensus', 'fundamentals', 'flows'), the sources with stored data when its
-- stock_grades rows were last written. Another model, rows without this record, or a source a graded symbol
-- lacked rebuilds the account's rows over the last 183 days from the inputs as of each day. Before another
-- model's rows are rebuilt they are copied to stock_grade_archive.
CREATE TABLE IF NOT EXISTS stock_grade_builds (
  user_id INTEGER PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
  model   INTEGER NOT NULL,
  sources TEXT    NOT NULL
) STRICT;

-- The stock_grades rows an account had under an earlier grade model (stock_grades.go), copied when a model
-- change rebuilt them: the same columns with the model that wrote them (1: rows without a build record).
-- grade is on that model's scale (+3 .. -3 up to model 5). Nothing reads it but a later comparison of
-- models; rows are never pruned.
CREATE TABLE IF NOT EXISTS stock_grade_archive (
  user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  model   INTEGER NOT NULL,
  symbol  TEXT    NOT NULL,
  date    TEXT    NOT NULL,
  grade   INTEGER NOT NULL,
  score   REAL    NOT NULL,
  basis   TEXT    NOT NULL,
  rank    INTEGER,
  count   INTEGER NOT NULL,
  factors TEXT    NOT NULL,
  PRIMARY KEY (user_id, model, symbol, date)
) STRICT, WITHOUT ROWID;

-- Daily fundamentals of a tracked stock (stock_fundamentals.go), one row per Seoul date, not per account.
-- Only the source figures are stored; market cap, PER, PBR, dividend yield and ROE are derived on read.
-- Amounts are in the stock's currency; foreign_rate is the percent of listed shares held by foreigners.
-- period: fiscal year of the DART business report behind eps, bps and dps (NULL for US stocks).
-- statement_source: 'dart' (KR) or 'kis' (US) for eps, bps and dps. statements_at: Unix seconds of that
-- fetch (NULL: not fetched). missing: JSON object of field -> reason for every NULL figure. The grades read
-- the newest row before each graded day; rows older than 213 days and rows of untracked symbols are pruned.
CREATE TABLE IF NOT EXISTS stock_fundamentals (
  symbol           TEXT NOT NULL,
  date             TEXT NOT NULL,
  currency         TEXT NOT NULL CHECK (currency IN ('KRW', 'USD')),
  price            REAL,
  shares           REAL,
  eps              REAL,
  bps              REAL,
  dps              REAL,
  foreign_rate     REAL,
  period           TEXT,
  quote_source     TEXT NOT NULL,
  statement_source TEXT,
  statements_at    INTEGER,
  missing          TEXT NOT NULL,
  PRIMARY KEY (symbol, date)
) STRICT, WITHOUT ROWID;

-- Daily investor flows of a tracked domestic stock (stock_flows.go), one row per KRX trading day, not per
-- account. Three KIS quotations fill their own columns, NULL until fetched: net buy value of individuals,
-- foreigners and institutions and the traded value (KRW); traded and short-sold volume (shares); the
-- lending balance (shares, and KRW when given). The grades read the rows before each graded day; rows
-- older than 223 days and rows of untracked symbols are pruned.
CREATE TABLE IF NOT EXISTS stock_flows (
  symbol          TEXT NOT NULL,
  date            TEXT NOT NULL,
  individual_net  REAL,
  foreign_net     REAL,
  institution_net REAL,
  traded_value    REAL,
  volume          REAL,
  short_volume    REAL,
  lending_balance REAL,
  lending_value   REAL,
  PRIMARY KEY (symbol, date)
) STRICT, WITHOUT ROWID;

-- Daily FINRA short sale volume of a collected US stock (stock_short_volume.go), one row per US trading day,
-- not per account: short_volume and total_volume are the shares FINRA's facilities (off-exchange trades)
-- reported that day, from the consolidated CNMS file. The US flow factor of the grades reads the rows before
-- each graded day; rows older than 223 days and rows of symbols no longer collected are pruned.
CREATE TABLE IF NOT EXISTS stock_short_volume (
  symbol       TEXT NOT NULL,
  date         TEXT NOT NULL,
  short_volume REAL NOT NULL,
  total_volume REAL NOT NULL,
  PRIMARY KEY (symbol, date)
) STRICT, WITHOUT ROWID;

-- Daily option metrics of a tracked US stock (stock_options.go, #32), one row per New York trading day,
-- not per account, from the closing option quotes Yahoo reports. price: the regular-session close. iv: the
-- 30-day at-the-money implied volatility (annualized fraction). skew: 25-delta put minus 25-delta call
-- volatility at 30 days, NULL when a wing is not priced. earnings_date: the next earnings date within 90
-- days (New York), NULL without one; earnings_estimated: Yahoo marks it an estimate. move: the at-the-money
-- straddle over the forward of move_expiry, the first expiry after earnings_date; NULL without a priced
-- straddle. Rows of symbols no longer tracked are pruned.
CREATE TABLE IF NOT EXISTS stock_option_snapshots (
  symbol             TEXT    NOT NULL,
  date               TEXT    NOT NULL,
  price              REAL    NOT NULL CHECK (price > 0),
  iv                 REAL    NOT NULL CHECK (iv > 0),
  skew               REAL,
  earnings_date      TEXT,
  earnings_estimated INTEGER NOT NULL CHECK (earnings_estimated IN (0, 1)),
  move               REAL    CHECK (move > 0),
  move_expiry        TEXT,
  PRIMARY KEY (symbol, date)
) STRICT, WITHOUT ROWID;

-- Auxiliary sentiment observations (market_sentiment.go), shared by every account. series: KOSPI200
-- option totals 'KOSPI200_CALL_VOLUME', 'KOSPI200_PUT_VOLUME', 'KOSPI200_CALL_OI', 'KOSPI200_PUT_OI'
-- (data.go.kr), 'VKOSPI' (data.go.kr), 'KOSPI200_ATM_IV' (KIS), the Cboe FRED ids 'VXNCLS', 'VXAPLCLS',
-- 'VXAZNCLS', 'VXGOGCLS', 'VXGSCLS', 'VXIBMCLS', and 'PPI_DRAM', 'PPI_FLASH' (ECOS, monthly).
-- date: YYYY-MM-DD of the market (a month is its first day). fetched_at: Unix seconds of the last write.
-- Rows older than 450 days are pruned.
CREATE TABLE IF NOT EXISTS market_sentiment (
  series     TEXT    NOT NULL,
  date       TEXT    NOT NULL,
  value      REAL    NOT NULL,
  fetched_at INTEGER NOT NULL,
  PRIMARY KEY (series, date)
) STRICT, WITHOUT ROWID;

-- News headlines of tracked stocks from KIS (stock_news.go), shared by every account. id: the KIS
-- news serial (KR cntt_usiq_srno, US news_key). at: RFC 3339 UTC. press: the provider KIS names. KIS
-- gives no article URL. Rows older than 14 days and rows of untracked symbols are pruned.
CREATE TABLE IF NOT EXISTS stock_news (
  symbol TEXT NOT NULL,
  id     TEXT NOT NULL,
  at     TEXT NOT NULL,
  title  TEXT NOT NULL,
  press  TEXT NOT NULL,
  PRIMARY KEY (symbol, id)
) STRICT, WITHOUT ROWID;

-- Discord morning summaries (morning_summary.go): one row per Seoul date a summary was sent, so a
-- restart never sends a day twice. sent_at (Unix ms) is where the next summary's new filings start.
CREATE TABLE IF NOT EXISTS discord_summaries (
  date    TEXT    NOT NULL PRIMARY KEY,
  sent_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

-- Achieved and expired theses a sent morning summary has reported (or found already decided before
-- the first summary), so each verdict is posted once.
CREATE TABLE IF NOT EXISTS discord_summary_theses (
  thesis_id INTEGER NOT NULL PRIMARY KEY REFERENCES stock_theses (id) ON DELETE CASCADE
) STRICT;

-- Price alerts of an account (stock_alerts.go): a Discord message when the symbol's live quote reaches
-- price during its market's regular session. direction is fixed when written from the quote then:
-- 'above' for a price over it, 'below' for one under it. armed 0: alerted at fired_at (Unix ms) at
-- fired_price, and silent until the quote moves back past price by the reset band, which arms it again.
-- Rows are deleted by the account (or with it).
CREATE TABLE IF NOT EXISTS stock_price_alerts (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id     INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  symbol      TEXT    NOT NULL,
  name        TEXT    NOT NULL,
  currency    TEXT    NOT NULL CHECK (currency IN ('KRW', 'USD')),
  direction   TEXT    NOT NULL CHECK (direction IN ('above', 'below')),
  price       REAL    NOT NULL CHECK (price > 0),
  created_at  INTEGER NOT NULL,
  armed       INTEGER NOT NULL CHECK (armed IN (0, 1)),
  fired_at    INTEGER,
  fired_price REAL
) STRICT;

CREATE INDEX IF NOT EXISTS stock_price_alerts_user ON stock_price_alerts (user_id, symbol);

-- Alert settings of an account (stock_alerts.go). thesis_near: the distance to an open thesis' target,
-- in percent of the price, at which a Discord message goes out; 0 turns those alerts off. Without a row
-- the default applies.
CREATE TABLE IF NOT EXISTS stock_alert_settings (
  user_id     INTEGER PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
  thesis_near REAL    NOT NULL CHECK (thesis_near BETWEEN 0 AND 20)
) STRICT;

-- Open theses whose target a Discord alert reported near (stock_alerts.go): armed 0 since fired_at
-- (Unix ms), until the price moves back out of the near band by the reset band. No row: armed.
CREATE TABLE IF NOT EXISTS discord_thesis_alerts (
  thesis_id INTEGER NOT NULL PRIMARY KEY REFERENCES stock_theses (id) ON DELETE CASCADE,
  armed     INTEGER NOT NULL CHECK (armed IN (0, 1)),
  fired_at  INTEGER NOT NULL
) STRICT;

-- Important filings a Discord alert reported (stock_filing_alerts.go), so each one is posted once.
-- filing_id: the StockDisclosure id (DART rcept_no, EDGAR accession number). sent_at: Unix ms; rows
-- older than 7 days are pruned (only filings of the last day alert).
CREATE TABLE IF NOT EXISTS discord_filing_alerts (
  symbol    TEXT    NOT NULL,
  filing_id TEXT    NOT NULL,
  sent_at   INTEGER NOT NULL,
  PRIMARY KEY (symbol, filing_id)
) STRICT, WITHOUT ROWID;

-- Breaking headlines a Discord alert reported (stock_news_alerts.go), so each story is posted once.
-- news_key: '<market>:<stock_news.id>' (KR or US). title_key: the title without its breaking tags,
-- letters and digits only, lower case; a headline matching either is not posted again. sent_at: Unix
-- ms; rows older than 7 days are pruned (only headlines of the last hour alert).
CREATE TABLE IF NOT EXISTS discord_news_alerts (
  news_key  TEXT    NOT NULL PRIMARY KEY,
  title_key TEXT    NOT NULL,
  sent_at   INTEGER NOT NULL
) STRICT, WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS discord_news_alerts_title ON discord_news_alerts (title_key);

-- AI summaries of the watchlist's filings (filing_digest.go): one row per symbol and daily run that
-- found filings no earlier summary covered. lines: at most three lines DeepSeek (model) wrote from the
-- filings' titles, joined by '\n'. filings: JSON array of the covered filings ({id, date, title, form,
-- url}), the originals the page links. created_at: Unix ms of the run. Rows older than 90 days are pruned.
CREATE TABLE IF NOT EXISTS filing_digests (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  symbol     TEXT    NOT NULL,
  created_at INTEGER NOT NULL,
  model      TEXT    NOT NULL,
  lines      TEXT    NOT NULL,
  filings    TEXT    NOT NULL
) STRICT;

CREATE INDEX IF NOT EXISTS filing_digests_symbol ON filing_digests (symbol, created_at);

-- Daily runs of the AI filing summaries (filing_digest.go): one row per Seoul date, written when the
-- run starts so a day runs once. calls: DeepSeek requests; tokens: the tokens they reported (the
-- estimate when a call reported none), counted against the daily caps. Rows older than 90 days are pruned.
CREATE TABLE IF NOT EXISTS filing_digest_runs (
  date       TEXT    NOT NULL PRIMARY KEY,
  started_at INTEGER NOT NULL,
  calls      INTEGER NOT NULL,
  tokens     INTEGER NOT NULL
) STRICT, WITHOUT ROWID;
