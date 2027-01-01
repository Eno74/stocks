-- SQLite schema of the stocks service, embedded and applied at startup (CREATE IF NOT EXISTS).
-- Spec: docs/data-model.md. Timestamps are Unix milliseconds (UTC) unless a column says otherwise.
-- Per-account tables carry user_id (stock_watchlist, stock_grades, stock_grade_builds,
-- stock_grade_archive, stock_theses, stock_price_alerts, stock_alert_settings); discord_summaries,
-- discord_summary_theses, discord_thesis_alerts, discord_filing_alerts and discord_news_alerts record
-- what the owner's Discord messages said; the trading_* and trade_* tables are the owner's auto-trading
-- ledger; every other table is market data shared by all accounts.

-- Accounts. google_sub: the account's unique key, the Google subject of an account the former Google
-- sign-in made, 'tailnet:' and the tailnet login for one made on the tailnet login's first request. The
-- tailnet login uses the account whose email is STOCKS_OWNER_EMAIL.
CREATE TABLE IF NOT EXISTS users (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  google_sub TEXT    NOT NULL UNIQUE,
  email      TEXT    NOT NULL,
  created_at INTEGER NOT NULL
) STRICT;

-- The former Google sign-in's sessions; the page is opened through tailscale serve without one.
DROP INDEX IF EXISTS sessions_user;
DROP TABLE IF EXISTS sessions;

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
-- current prices and of stock_daily_candles. Symbols: every stocks account's watchlist, the symbols of open
-- theses and those the paper trading sleeves read (their total returns), in our (Toss) form. date:
-- market-local 'YYYY-MM-DD', back to 20 years. close is adjusted for splits, adj_close for splits and
-- dividends; a symbol whose newest stored bar stops matching Yahoo is
-- replaced whole, with its splits and dividends. Rows of symbols no longer collected are pruned. The indices
-- behind the market level card (market_level.go) are here too, under Yahoo's symbols: '^GSPC', '^SP500TR'
-- and '^KS11', back to 1987 where Yahoo has them.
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
-- theses read them to keep a first judgement on the start price's basis (stock_theses.go) and the trading
-- ledger to count its shares (trade_splits).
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
-- for 60 days are pruned. The copies of the auto-trading stocks sleeve's candidates are fetched again
-- every three hours (trading_filings.go): its entry vetoes read them.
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

-- Analysts' mean estimate of a US fiscal quarter as Alpha Vantage gave it in the days before the announced
-- earnings release (stock_release_estimates.go): each fetch one row, added and never changed or pruned, so
-- the estimate before a release can be told from what Alpha Vantage shows after it (the earnings drift
-- measures its surprise against these only). source 'calendar': the daily EARNINGS_CALENDAR row of every
-- collected US symbol (tracked, grade universe, drift candidates), EPS in cents only; 'estimates': the
-- EARNINGS_ESTIMATES fiscal-quarter row, with the analyst counts and the revenue estimate. period_end: the
-- fiscal quarter's end; release_date: the New York date of the release as announced at the fetch, one to
-- seven days after the fetch's New York date, and timing 'pre' or 'post', as the calendar announced them;
-- fetched_at: Unix seconds of the fetch.
CREATE TABLE IF NOT EXISTS stock_release_estimates (
  symbol           TEXT    NOT NULL,
  period_end       TEXT    NOT NULL,
  source           TEXT    NOT NULL CHECK (source IN ('calendar', 'estimates')),
  fetched_at       INTEGER NOT NULL,
  release_date     TEXT    NOT NULL,
  timing           TEXT    CHECK (timing IN ('pre', 'post')),
  eps              REAL    NOT NULL,
  eps_analysts     INTEGER,
  revenue          REAL,
  revenue_analysts INTEGER,
  PRIMARY KEY (symbol, period_end, source, fetched_at)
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
-- eps of a US stock is the KIS amount, negative when the net income of the four quarters to income_end in
-- the company's SEC filings is a loss. income_at: Unix seconds SEC answered for this amount (NULL: not yet);
-- with income_end NULL SEC has no such quarters, and a loss may stand as a profit. Both were added later
-- (store.go addedColumns).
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
  income_end       TEXT,
  income_at        INTEGER,
  PRIMARY KEY (symbol, date)
) STRICT, WITHOUT ROWID;

-- Daily investor flows of a tracked domestic stock (stock_flows.go), one row per KRX trading day, not per
-- account. Each source fills its own columns, NULL until fetched: net buy value of individuals,
-- foreigners and institutions, the traded value and the net buy value of seven kinds of institutions
-- (KRW, KIS); traded and short-sold volume (shares, KIS); the lending balance (shares, and KRW when given,
-- KIS); the margin loan balance (shares) and its share of the listed shares (percent, Toss); the reported
-- short position (shares, KRW, percent of the listed shares, KRX). The grades read the rows before each
-- graded day (the institution kinds, margin loans and short positions are shown only); rows older than
-- 223 days and rows of untracked symbols are pruned. Columns after lending_value were added later
-- (store.go addedColumns).
CREATE TABLE IF NOT EXISTS stock_flows (
  symbol              TEXT NOT NULL,
  date                TEXT NOT NULL,
  individual_net      REAL,
  foreign_net         REAL,
  institution_net     REAL,
  traded_value        REAL,
  volume              REAL,
  short_volume        REAL,
  lending_balance     REAL,
  lending_value       REAL,
  pension_net         REAL,
  fin_invest_net      REAL,
  trust_net           REAL,
  private_equity_net  REAL,
  insurance_net       REAL,
  bank_net            REAL,
  other_finance_net   REAL,
  credit_balance      REAL,
  credit_rate         REAL,
  short_balance       REAL,
  short_balance_value REAL,
  short_balance_rate  REAL,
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

-- Market-wide flows shown on the home page (market_flows.go), shared by every account and read by no
-- grade or trading check. series: 'PROGRAM_ARB_<market>', 'PROGRAM_NONARB_<market>' (KIS, net buy KRW),
-- 'INVESTOR_<kind>_<market>' (Toss, net buy KRW; market 'KOSPI' or 'KOSDAQ'), 'K200F_OI',
-- 'K200F_FRONT_OI' (contracts), 'K200F_BASIS', 'K200F_THEORY_BASIS' (points), 'K200F_GAP' (percent),
-- 'ETF_SHARES:<symbol>', 'ETF_NAV:<symbol>' (KIS), 'CREDIT_LOAN', 'CREDIT_LOAN_KOSPI',
-- 'CREDIT_LOAN_KOSDAQ', 'INVESTOR_DEPOSIT', 'UNSETTLED', 'FORCED_SALE' (KRW), 'FORCED_SALE_SHARE'
-- (percent; data.go.kr KOFIA), 'DTWEXBGS' (FRED) and 'DXY' (Yahoo). date: YYYY-MM-DD of the market.
-- fetched_at: Unix seconds of the last write. Rows older than 200 days are pruned.
CREATE TABLE IF NOT EXISTS market_flows (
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

-- Weekly reviews (weekly_review.go): one row per week, keyed by its Monday (Seoul date), written when
-- the review is made so a week is made and posted once. late 1: made after its Sunday's time (the
-- server was off). report: the numbers (WeeklyReport JSON: rates and counts of the trading ledger, the
-- week's theses, next week's schedule). ai_*: the DeepSeek call: status ('pending' while it runs,
-- 'ok', 'off' without a key, 'over_budget', 'failed', 'rejected' when no sentence passed the checks),
-- model, prompt and raw answer (NULL when not called), the sentences kept (newline-separated), the
-- reported tokens and the cost in won the month's budget counts. sent_at (Unix ms): the Discord post
-- went out; send_error: why it did not. Kept.
CREATE TABLE IF NOT EXISTS weekly_reviews (
  week             TEXT    NOT NULL PRIMARY KEY,
  created_at       INTEGER NOT NULL,
  late             INTEGER NOT NULL CHECK (late IN (0, 1)),
  report           TEXT    NOT NULL,
  ai_status        TEXT    NOT NULL CHECK (ai_status IN ('pending', 'ok', 'off', 'over_budget', 'failed', 'rejected')),
  ai_model         TEXT,
  ai_prompt        TEXT,
  ai_answer        TEXT,
  ai_lines         TEXT    NOT NULL DEFAULT '',
  ai_input_tokens  INTEGER NOT NULL DEFAULT 0,
  ai_output_tokens INTEGER NOT NULL DEFAULT 0,
  ai_cost_krw      REAL    NOT NULL DEFAULT 0,
  sent_at          INTEGER,
  send_error       TEXT
) STRICT, WITHOUT ROWID;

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

-- Auto-trading ledger (internal/trading/ledger.go, docs/trading.md 8): the owner's bot orders and the
-- state that gates them, not per account. No account number, balance or broker credential is stored.
-- broker 'paper' (the in-server simulator), 'kis-mock' (KIS mock trading) or 'toss' (the real account);
-- mode 'paper', 'mock' or 'live', each tied to its broker. sleeve: the part of the trading capital the
-- row belongs to, each run by one strategy (docs/trading.md 5), named by the owner. Prices and order
-- amounts are in the row's currency; the capital, costs and profits are in won, a dollar fill changed at
-- its fx. date: the trading day, the Seoul date of 07:00 Seoul to 07:00 the next day (a KRX session and
-- the NYSE session of the same New York date). Signals, intents, order events and the audit are never
-- deleted; signals, order events and the audit are append-only, an intent only moves its state. The
-- sleeve and won columns came after the tables shipped (still empty); store.Open drops an empty table
-- without its sleeve column so this schema creates it anew (internal/store/store.go).
--
-- book: the paper book a row belongs to (docs/trading.md 14): 'A' the rules in use, 'B' the trial
-- configuration run beside it on the same inputs. Each book has its own state, limits, signals, intents,
-- events, snapshots, audit, decisions and paper orders; nothing of one is read for the other. The column
-- came after the tables shipped: store.Open gives the rows written before it book 'A'.

-- The saved trading state, one row a book: mode as the web set it ('off' .. 'live', never above the
-- STOCKS_TRADING_MODE cap), halt 'active', 'reducing' (no new buys, only sells and cancels) or 'halted'
-- (no orders), reason of the last change ('' for none), changed_at Unix ms and changed_by its actor.
-- No row: mode 'off', halted. Each change appends a trading_audit row in the same transaction.
CREATE TABLE IF NOT EXISTS trading_state (
  book       TEXT    NOT NULL DEFAULT 'A' PRIMARY KEY CHECK (book IN ('A', 'B')),
  mode       TEXT    NOT NULL CHECK (mode IN ('off', 'paper', 'mock', 'live')),
  halt       TEXT    NOT NULL CHECK (halt IN ('active', 'reducing', 'halted')),
  reason     TEXT    NOT NULL,
  changed_at INTEGER NOT NULL,
  changed_by TEXT    NOT NULL CHECK (changed_by IN ('web', 'discord', 'auto'))
) STRICT;

-- Risk limits set by the owner: key -> value in the limit's unit for the whole account (sleeve '') or
-- one sleeve, changed_at Unix ms. An account row only tightens a STOCKS_TRADING_MAX_* cap and replaces
-- a paper default; a sleeve row only tightens what the sleeve inherits (docs/trading.md 5). No row: the
-- cap, default or inherited value applies. Each change appends a trading_audit row.
CREATE TABLE IF NOT EXISTS trading_limits (
  book       TEXT    NOT NULL DEFAULT 'A' CHECK (book IN ('A', 'B')),
  sleeve     TEXT    NOT NULL,
  key        TEXT    NOT NULL,
  value      REAL    NOT NULL CHECK (value >= 0),
  changed_at INTEGER NOT NULL,
  PRIMARY KEY (book, sleeve, key)
) STRICT, WITHOUT ROWID;

-- Targets a strategy run produced, one row per symbol: the sleeve, strategy name and version, the mode
-- it ran under, as_of (Unix ms) the time of the data it judged. target_kind 'quantity' (shares) or
-- 'weight' (fraction of the sleeve's capital, 0..1). evidence: JSON object of the indicator values it
-- used. created_at Unix ms. note: JSON object of what the engine saw around the order it made of the
-- target (the decision's rest, the shares held, wanted and after the adjustment, the order's shares and
-- the adjustment that cut new buys; docs/trading.md 8 '화면 API'), NULL for a signal written before it
-- or outside the engine (a backtest). Append-only.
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
  book        TEXT    NOT NULL DEFAULT 'A' CHECK (book IN ('A', 'B')),
  note        TEXT    CHECK (note IS NULL OR json_valid(note)),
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

-- Orders the executor decided, written (and committed) before anything is sent. client_order_id: the
-- unique key sent to the broker (Toss clientOrderId). sleeve: the sleeve that decided it. signal_id:
-- the signal behind it, NULL for none.
-- market 'KR' (KRW) or 'US' (USD); side 'buy' or 'sell'; order_type 'limit' (limit_price set) or
-- 'market'; expected_amount the estimated order value. risk_passed and risk: the risk check's verdict
-- and its JSON (the values and limits it compared); a failed check is stored 'rejected' and never sent.
-- state 'submitting' .. 'stuck' (docs/trading.md 7); 'filled', 'canceled' and 'rejected' are final.
-- broker_order_id: the broker's order id once known, then fixed. created_at, updated_at Unix ms.
-- The terms never change; one intent per book, broker and symbol is in flight (submitting, accepted,
-- partially_filled, unknown or stuck), whatever its sleeve: two sleeves' orders of a symbol go one
-- after the other, never netted.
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
  book            TEXT    NOT NULL DEFAULT 'A' CHECK (book IN ('A', 'B')),
  CHECK ((order_type = 'limit') = (limit_price IS NOT NULL)),
  CHECK ((market = 'KR') = (currency = 'KRW')),
  CHECK (broker = CASE mode WHEN 'paper' THEN 'paper' WHEN 'mock' THEN 'kis-mock' ELSE 'toss' END),
  CHECK (risk_passed = 1 OR (state = 'rejected' AND broker_order_id IS NULL))
) STRICT;

CREATE UNIQUE INDEX IF NOT EXISTS trade_intents_in_flight ON trade_intents (book, broker, symbol)
  WHERE state IN ('submitting', 'accepted', 'partially_filled', 'unknown', 'stuck');
CREATE INDEX IF NOT EXISTS trade_intents_created ON trade_intents (created_at);

CREATE TRIGGER IF NOT EXISTS trade_intents_terms_fixed
BEFORE UPDATE OF id, client_order_id, sleeve, signal_id, broker, mode, symbol, market, currency, side,
  order_type, quantity, limit_price, expected_amount, risk_passed, risk, created_at, book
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

-- What happened to an intent, in order (id). sleeve and book: the intent's. at: Unix ms. kind 'sent' (the
-- request went out), 'accepted', 'partially_filled', 'filled', 'rejected', 'canceled', 'unknown' (an
-- answer that did not settle the outcome), 'stuck' (the outcome cannot be settled; the symbol waits for
-- the owner) or 'reconciled' (a check against the broker that changed nothing). filled_quantity and
-- avg_price: the intent's cumulative fills and their average price as of the event, NULL when it
-- reports none.
-- broker_order_id: the broker's order id the event carried; request_id: the broker's request id (Toss
-- requestId, for inquiries); error_code: the broker's error code (Toss error.code, KIS msg_cd). fx: the
-- won per unit of the intent's currency the event's fills are booked at (1 for KRW, the USD/KRW rate
-- for USD), NULL when it reports none. Append-only.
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
  book            TEXT    NOT NULL DEFAULT 'A' CHECK (book IN ('A', 'B')),
  CHECK (kind NOT IN ('partially_filled', 'filled') OR filled_quantity > 0),
  CHECK ((coalesce(filled_quantity, 0) > 0) = (avg_price IS NOT NULL)),
  CHECK ((coalesce(filled_quantity, 0) > 0) = (fx IS NOT NULL))
) STRICT;

CREATE INDEX IF NOT EXISTS trade_order_events_intent ON trade_order_events (intent_id, id);

CREATE TRIGGER IF NOT EXISTS trade_order_events_sleeve
BEFORE INSERT ON trade_order_events
WHEN (NEW.sleeve, NEW.book) IS NOT (SELECT sleeve, book FROM trade_intents WHERE id = NEW.intent_id)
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

-- A sleeve's holdings at the end of a trading day, one snapshot per day, book, broker and sleeve (written
-- whole): of each symbol it holds, the shares, avg_price their average price in the symbol's currency,
-- cost their cost in won, close the last trade at the end of the day and fx the won per unit of the
-- currency then (1 for KRW). Rows of symbols not held are not written.
CREATE TABLE IF NOT EXISTS trade_positions_daily (
  date      TEXT NOT NULL,
  book      TEXT NOT NULL DEFAULT 'A' CHECK (book IN ('A', 'B')),
  broker    TEXT NOT NULL CHECK (broker IN ('paper', 'kis-mock', 'toss')),
  sleeve    TEXT NOT NULL CHECK (sleeve <> ''),
  symbol    TEXT NOT NULL,
  currency  TEXT NOT NULL CHECK (currency IN ('KRW', 'USD')),
  quantity  REAL NOT NULL CHECK (quantity > 0),
  avg_price REAL NOT NULL CHECK (avg_price > 0),
  cost      REAL NOT NULL CHECK (cost > 0),
  close     REAL NOT NULL CHECK (close > 0),
  fx        REAL NOT NULL CHECK (fx > 0),
  PRIMARY KEY (date, book, broker, sleeve, symbol)
) STRICT, WITHOUT ROWID;

-- A sleeve's profit and loss of a trading day in won, per book and broker: realized (sells against their average
-- won cost), fees and taxes of the day, unrealized at the end of the day, capital the sleeve's capital
-- it is measured against. The account's is the sum of its sleeves'. Rewritten when the day is
-- recomputed.
CREATE TABLE IF NOT EXISTS trade_pnl_daily (
  date       TEXT NOT NULL,
  book       TEXT NOT NULL DEFAULT 'A' CHECK (book IN ('A', 'B')),
  broker     TEXT NOT NULL CHECK (broker IN ('paper', 'kis-mock', 'toss')),
  sleeve     TEXT NOT NULL CHECK (sleeve <> ''),
  realized   REAL NOT NULL,
  unrealized REAL NOT NULL,
  fees       REAL NOT NULL CHECK (fees >= 0),
  taxes      REAL NOT NULL CHECK (taxes >= 0),
  capital    REAL NOT NULL CHECK (capital > 0),
  PRIMARY KEY (date, book, broker, sleeve)
) STRICT, WITHOUT ROWID;

-- Changes to a book's trading state, limits and stuck symbols, in order (id): at Unix ms, actor 'web' (the
-- owner's page: user_id and session, the SHA-256 of the tailnet login, or of the Google sign-in session's
-- token_hash in rows from before the tailnet), 'discord' or 'auto'
-- (the server, e.g. a loss limit or a reconciliation mismatch). action 'mode', 'limit', 'halt',
-- 'reduce', 'resume' or 'release' (a stuck symbol cleared). detail: JSON of what changed. Append-only.
-- A live web resume includes throughEvent, the book's last order event id at resume (0 for none).
CREATE TABLE IF NOT EXISTS trading_audit (
  id      INTEGER PRIMARY KEY AUTOINCREMENT,
  at      INTEGER NOT NULL,
  actor   TEXT    NOT NULL CHECK (actor IN ('web', 'discord', 'auto')),
  action  TEXT    NOT NULL CHECK (action IN ('mode', 'limit', 'halt', 'reduce', 'resume', 'release')),
  user_id INTEGER,
  session BLOB    CHECK (length(session) = 32),
  detail  TEXT    NOT NULL CHECK (json_valid(detail)),
  book    TEXT    NOT NULL DEFAULT 'A' CHECK (book IN ('A', 'B')),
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

-- The cash distributions a book's ledger booked to its sleeves (internal/trading/dividends.go,
-- docs/trading.md 8 '분배금'), in order (id): a stored distribution (stock_dividends) of symbol with the
-- market-local ex_date, booked once per book, broker, sleeve, symbol and ex_date on the shares the sleeve
-- held before the ex-date (the start of its trading day). amount: per share in currency; rate: the tax
-- withheld (0.154 for a KRX listing, 0.15 for a US one); fx: the won per unit it was booked at (1 for
-- KRW); net: the won after the tax, shares × amount × (1 − rate) × fx. pay_date: the estimated pay date,
-- the trading day the realized profit counts it on. at: Unix ms when the server booked it. Append-only.
CREATE TABLE IF NOT EXISTS trade_dividends (
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  book     TEXT    NOT NULL CHECK (book IN ('A', 'B')),
  broker   TEXT    NOT NULL CHECK (broker IN ('paper', 'kis-mock', 'toss')),
  sleeve   TEXT    NOT NULL CHECK (sleeve <> ''),
  symbol   TEXT    NOT NULL,
  market   TEXT    NOT NULL CHECK (market IN ('KR', 'US')),
  currency TEXT    NOT NULL CHECK (currency IN ('KRW', 'USD')),
  ex_date  TEXT    NOT NULL,
  pay_date TEXT    NOT NULL CHECK (pay_date > ex_date),
  shares   REAL    NOT NULL CHECK (shares > 0),
  amount   REAL    NOT NULL CHECK (amount > 0),
  rate     REAL    NOT NULL CHECK (rate >= 0 AND rate < 1),
  fx       REAL    NOT NULL CHECK (fx > 0),
  net      REAL    NOT NULL CHECK (net > 0),
  at       INTEGER NOT NULL,
  UNIQUE (book, broker, sleeve, symbol, ex_date),
  CHECK ((market = 'KR') = (currency = 'KRW')),
  CHECK (currency = 'USD' OR fx = 1)
) STRICT;

CREATE TRIGGER IF NOT EXISTS trade_dividends_no_update
BEFORE UPDATE ON trade_dividends
BEGIN
  SELECT RAISE(ABORT, 'booked distributions are append-only');
END;

CREATE TRIGGER IF NOT EXISTS trade_dividends_no_delete
BEFORE DELETE ON trade_dividends
BEGIN
  SELECT RAISE(ABORT, 'booked distributions are append-only');
END;

-- The splits and reverse splits the trading ledger counts (internal/trading/splits.go, docs/trading.md 8
-- '액면분할과 병합'), in order (id), for every book: a stored split (stock_splits) of a symbol a book held,
-- booked once the prices agreed with it. From the trading day effective on, denominator shares of symbol
-- are numerator shares. ex_date: the market-local date the data gives it; effective is a later day when
-- the prices changed only then. price: a trade after the split in the symbol's currency and fx the won
-- per unit then (1 for KRW), read at priced_at (Unix ms): what a part of a share left over is paid at.
-- at: Unix ms when it was booked. The newest row of a symbol and ex_date counts: a ratio corrected later
-- is a new row. The orders and fills stay as they were. Append-only.
CREATE TABLE IF NOT EXISTS trade_splits (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  symbol      TEXT    NOT NULL CHECK (symbol <> ''),
  ex_date     TEXT    NOT NULL,
  effective   TEXT    NOT NULL CHECK (effective >= ex_date),
  numerator   REAL    NOT NULL CHECK (numerator > 0),
  denominator REAL    NOT NULL CHECK (denominator > 0),
  price       REAL    NOT NULL CHECK (price > 0),
  fx          REAL    NOT NULL CHECK (fx > 0),
  priced_at   INTEGER NOT NULL,
  at          INTEGER NOT NULL
) STRICT;

CREATE INDEX IF NOT EXISTS trade_splits_symbol ON trade_splits (symbol, ex_date, id);

CREATE TRIGGER IF NOT EXISTS trade_splits_no_update
BEFORE UPDATE ON trade_splits
BEGIN
  SELECT RAISE(ABORT, 'booked splits are append-only');
END;

CREATE TRIGGER IF NOT EXISTS trade_splits_no_delete
BEFORE DELETE ON trade_splits
BEGIN
  SELECT RAISE(ABORT, 'booked splits are append-only');
END;

-- The known prices of the symbols the trading ledger holds (internal/trading/marks.go): the last one read
-- on the shares of day, the market-local date of the last session opened before the trade. A split without
-- data is told from them. at: Unix ms of the trade, or of the reading of a collected close. jump: while the
-- price is in doubt, the split ratio it has been away from this known price; NULL otherwise. A price in
-- doubt, or one counted in its place, is never written.
CREATE TABLE IF NOT EXISTS trade_marks (
  symbol TEXT    NOT NULL CHECK (symbol <> ''),
  day    TEXT    NOT NULL,
  price  REAL    NOT NULL CHECK (price > 0),
  at     INTEGER NOT NULL,
  jump   REAL    CHECK (jump > 0),
  PRIMARY KEY (symbol, day)
) STRICT, WITHOUT ROWID;

-- The doubts whether a symbol split (internal/trading/doubts.go), for the bot that looks into them, over all
-- books: one row from the check that holds the symbol's orders until the one that does not, or for another
-- reason. why: the price jumped without data ('missing'), the data disagrees ('mismatch') or the broker counts
-- other shares ('broker'). For 'missing', ref_day and ref_price are the known price (trade_marks) that price,
-- the first one in doubt, is jump away from. outcome: a split was booked ('split'), the bot told it was none
-- ('released'), another doubt took its place ('replaced') or anything else ended it ('cleared'). Times: Unix ms.
CREATE TABLE IF NOT EXISTS trade_split_doubts (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  symbol    TEXT    NOT NULL CHECK (symbol <> ''),
  why       TEXT    NOT NULL CHECK (why IN ('missing', 'mismatch', 'broker')),
  ref_day   TEXT,
  ref_price REAL    CHECK (ref_price > 0),
  jump      REAL    CHECK (jump > 0),
  price     REAL    CHECK (price > 0),
  opened_at INTEGER NOT NULL,
  closed_at INTEGER,
  outcome   TEXT    CHECK (outcome IN ('split', 'released', 'replaced', 'cleared')),
  CHECK ((closed_at IS NULL) = (outcome IS NULL)),
  CHECK (why <> 'missing' OR ref_day IS NOT NULL AND ref_price IS NOT NULL AND jump IS NOT NULL AND price IS NOT NULL)
) STRICT;

CREATE UNIQUE INDEX IF NOT EXISTS trade_split_doubts_open ON trade_split_doubts (symbol) WHERE closed_at IS NULL;

-- The days that ended with a symbol's price in doubt (internal/trading/marks.go): the row of
-- trade_positions_daily has read_price, the price read, as its close, and trade_pnl_daily counts held_price,
-- the known price before the jump, in its place. A symbol a stop sold during the doubt has a row too.
-- settled_at: Unix ms when the doubt ended and the day's rows were measured anew at the close, with the
-- shares of the split if it was one; NULL before.
CREATE TABLE IF NOT EXISTS trade_day_doubts (
  book       TEXT    NOT NULL CHECK (book IN ('A', 'B')),
  broker     TEXT    NOT NULL CHECK (broker IN ('paper', 'kis-mock', 'toss')),
  date       TEXT    NOT NULL,
  symbol     TEXT    NOT NULL,
  held_price REAL    NOT NULL CHECK (held_price > 0),
  read_price REAL    NOT NULL CHECK (read_price > 0),
  settled_at INTEGER,
  PRIMARY KEY (book, broker, date, symbol)
) STRICT, WITHOUT ROWID;

-- The rounds of a paper book (internal/trading/rounds.go, docs/trading.md 14 '회차'), from its second on:
-- the book started anew, empty, at started_at (Unix ms). A running book reads the rows of the tables
-- above from its latest round's start on; the rows before it are the ended rounds' record and stay as
-- they were. No row: the book is in round 1, from its first row. Append-only.
CREATE TABLE IF NOT EXISTS trading_rounds (
  book       TEXT    NOT NULL CHECK (book IN ('A', 'B')),
  round      INTEGER NOT NULL CHECK (round > 1),
  started_at INTEGER NOT NULL,
  PRIMARY KEY (book, round)
) STRICT, WITHOUT ROWID;

CREATE TRIGGER IF NOT EXISTS trading_rounds_no_update
BEFORE UPDATE ON trading_rounds
BEGIN
  SELECT RAISE(ABORT, 'the rounds are append-only');
END;

CREATE TRIGGER IF NOT EXISTS trading_rounds_no_delete
BEFORE DELETE ON trading_rounds
BEGIN
  SELECT RAISE(ABORT, 'the rounds are append-only');
END;

-- The yearly reset of a compounding book's sleeves to their weights (internal/trading/compound.go,
-- docs/trading.md 14): on the trading day date, amount won moved to sleeve (below 0: from it), at Unix
-- ms. A sleeve's money is its weight of the starting capital, its realized profit and these.
-- Append-only.
CREATE TABLE IF NOT EXISTS trading_transfers (
  book   TEXT    NOT NULL CHECK (book IN ('A', 'B')),
  date   TEXT    NOT NULL,
  sleeve TEXT    NOT NULL CHECK (sleeve <> ''),
  amount REAL    NOT NULL,
  at     INTEGER NOT NULL,
  PRIMARY KEY (book, date, sleeve)
) STRICT, WITHOUT ROWID;

CREATE TRIGGER IF NOT EXISTS trading_transfers_no_update
BEFORE UPDATE ON trading_transfers
BEGIN
  SELECT RAISE(ABORT, 'the yearly resets are append-only');
END;

CREATE TRIGGER IF NOT EXISTS trading_transfers_no_delete
BEFORE DELETE ON trading_transfers
BEGIN
  SELECT RAISE(ABORT, 'the yearly resets are append-only');
END;

-- The stops the live engine keeps at its broker (internal/trading/stops.go, docs/trading.md 15): a
-- conditional order at Toss that sells a sleeve's whole holding of a symbol once it trades at
-- trigger_price, the holding's average price avg_price (in the symbol's currency) less width, at
-- limit_price or at the market when that is NULL, until expire_date (Seoul). client_order_id: the unique
-- key sent with it. state: 'placing' (written before it is sent, and while its outcome is unknown),
-- 'watching' (the broker has it: broker_stop_id), 'canceling' (a cancel whose outcome is unknown),
-- 'canceled' (by the engine), 'rejected' (the broker refused it: error_code, request_id), 'expired',
-- 'gone' (the broker no longer shows it and it placed no order: canceled in the app or by the broker)
-- and 'triggered' (it placed its order at triggered_at as the ledger learned: order_id once known,
-- intent_id the intent that books that order's fills). One stop of a book, broker, sleeve and symbol
-- stands at a time. created_at, updated_at, triggered_at Unix ms. The terms never change, an ended stop
-- neither, and no row is deleted.
CREATE TABLE IF NOT EXISTS trade_stops (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  book            TEXT    NOT NULL DEFAULT 'A' CHECK (book IN ('A', 'B')),
  broker          TEXT    NOT NULL CHECK (broker IN ('paper', 'kis-mock', 'toss')),
  sleeve          TEXT    NOT NULL CHECK (sleeve <> ''),
  symbol          TEXT    NOT NULL,
  market          TEXT    NOT NULL CHECK (market IN ('KR', 'US')),
  currency        TEXT    NOT NULL CHECK (currency IN ('KRW', 'USD')),
  client_order_id TEXT    NOT NULL UNIQUE,
  quantity        REAL    NOT NULL CHECK (quantity > 0),
  avg_price       REAL    NOT NULL CHECK (avg_price > 0),
  width           REAL    NOT NULL CHECK (width > 0 AND width < 1),
  trigger_price   REAL    NOT NULL CHECK (trigger_price > 0),
  limit_price     REAL    CHECK (limit_price > 0),
  expire_date     TEXT    NOT NULL,
  state           TEXT    NOT NULL CHECK (state IN ('placing', 'watching', 'canceling', 'canceled', 'rejected',
                                                    'expired', 'gone', 'triggered')),
  broker_stop_id  TEXT,
  order_id        TEXT,
  intent_id       INTEGER REFERENCES trade_intents (id),
  error_code      TEXT,
  request_id      TEXT,
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL,
  triggered_at    INTEGER,
  CHECK ((market = 'KR') = (currency = 'KRW')),
  CHECK (state <> 'triggered' OR triggered_at IS NOT NULL),
  CHECK (order_id IS NULL OR state = 'triggered'),
  CHECK (intent_id IS NULL OR order_id IS NOT NULL)
) STRICT;

CREATE UNIQUE INDEX IF NOT EXISTS trade_stops_standing ON trade_stops (book, broker, sleeve, symbol)
  WHERE state IN ('placing', 'watching', 'canceling');
CREATE INDEX IF NOT EXISTS trade_stops_triggered ON trade_stops (triggered_at) WHERE triggered_at IS NOT NULL;

CREATE TRIGGER IF NOT EXISTS trade_stops_terms_fixed
BEFORE UPDATE OF id, book, broker, sleeve, symbol, market, currency, client_order_id, quantity, avg_price, width,
  trigger_price, limit_price, expire_date, created_at
ON trade_stops
BEGIN
  SELECT RAISE(ABORT, 'trade stop terms are fixed');
END;

CREATE TRIGGER IF NOT EXISTS trade_stops_final
BEFORE UPDATE ON trade_stops
WHEN OLD.state IN ('canceled', 'rejected', 'expired', 'gone') OR (OLD.state = 'triggered' AND OLD.intent_id IS NOT NULL)
BEGIN
  SELECT RAISE(ABORT, 'an ended trade stop is final');
END;

CREATE TRIGGER IF NOT EXISTS trade_stops_no_delete
BEFORE DELETE ON trade_stops
BEGIN
  SELECT RAISE(ABORT, 'trade stops are never deleted');
END;

-- The decision ledger (internal/trading/decisions.go, docs/trading.md 13): each engine check, one row per
-- sleeve whose market had its order window open, so the decision can be replayed. Rows are pruned by
-- the retention (STOCKS_TRADING_DECISIONS_DAYS, STOCKS_TRADING_DECISIONS_MB), oldest first, and never
-- updated.
--
-- A decision configuration, kept once by hash (SHA-256 hex of config): config the JSON of the sleeves with
-- their strategies' names, versions and parameters, the limit caps and the mode's defaults, the symbols
-- the bot may trade, the quote book thresholds, the decision code version and the binary's revision;
-- env_hash the SHA-256 of the STOCKS_TRADING_* environment it came from (STOCKS_TRADING_LIVE_ACK aside);
-- code the decision code version; created_at Unix ms of the first record. Never pruned.
CREATE TABLE IF NOT EXISTS trade_decision_configs (
  hash       TEXT    NOT NULL PRIMARY KEY,
  config     TEXT    NOT NULL CHECK (json_valid(config)),
  env_hash   TEXT    NOT NULL,
  code       INTEGER NOT NULL,
  created_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

-- The stored inputs of a sleeve's decisions, kept once by hash (SHA-256 hex of inputs): the JSON of the
-- daily closes, earnings reports, grades, notices and filings cover of the sleeve's symbols and the
-- high-yield spread, as the engine read them from the store. bytes: the length of inputs; created_at
-- Unix ms of the first record. Deleted once no row of trade_decisions names it.
CREATE TABLE IF NOT EXISTS trade_decision_inputs (
  hash       TEXT    NOT NULL PRIMARY KEY,
  inputs     TEXT    NOT NULL CHECK (json_valid(inputs)),
  bytes      INTEGER NOT NULL,
  created_at INTEGER NOT NULL
) STRICT;

-- One sleeve's decision at one check of a book. at: Unix ms when the check had decided (every input was stored by
-- then); now: Unix ms of the check, the time its strategy judged. strategy and version: the sleeve's
-- strategy. config and inputs: its configuration and stored inputs. multiplier and adjust_source: the
-- adjustment of new buys applied (1 and '' for none). intents: how many intents it wrote. snapshot: JSON of
-- the rest of what it read (quotes and when they were read, the sleeve's holdings and cost, the newest
-- fill they count, capital, position weight, the USD/KRW rate, the leftovers the sweep sleeve took, when
-- the inputs were read, the halt state, the owner's limits); output: JSON of the strategy's decision, the
-- adjustment and each target's order, risk check books and verdict, and intent. bytes: the length of
-- snapshot and output.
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
  book          TEXT    NOT NULL DEFAULT 'A' CHECK (book IN ('A', 'B')),
  CHECK (now <= at),
  CHECK (broker = CASE mode WHEN 'paper' THEN 'paper' WHEN 'mock' THEN 'kis-mock' ELSE 'toss' END)
) STRICT;

CREATE INDEX IF NOT EXISTS trade_decisions_at ON trade_decisions (at, bytes);
CREATE INDEX IF NOT EXISTS trade_decisions_check ON trade_decisions (book, broker, now);
CREATE INDEX IF NOT EXISTS trade_decisions_sleeve ON trade_decisions (book, broker, sleeve, adjust_source);
CREATE INDEX IF NOT EXISTS trade_decisions_inputs ON trade_decisions (inputs);

CREATE TRIGGER IF NOT EXISTS trade_decisions_no_update
BEFORE UPDATE ON trade_decisions
BEGIN
  SELECT RAISE(ABORT, 'decision records are never updated');
END;

-- The paper broker's orders (internal/trading/paper.go, docs/trading.md 4): the in-server simulator's
-- own account, kept apart from the ledger so a restart reconciles the two as it would with a broker.
-- client_order_id: the ledger intent's key; sent again with the same terms it answers the same row.
-- symbol .. limit_price as in trade_intents. state 'open', 'filled' (whole, at avg_price, by the trade
-- of filled_at Unix ms) or 'canceled' (by the engine or at the end of the session it was placed in).
-- created_at Unix ms. The holdings are the filled rows replayed in fill order. No cash is kept. Each
-- book has an account of its own.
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
  book            TEXT    NOT NULL DEFAULT 'A' CHECK (book IN ('A', 'B')),
  CHECK ((order_type = 'limit') = (limit_price IS NOT NULL)),
  CHECK ((market = 'KR') = (currency = 'KRW')),
  CHECK ((state = 'filled') = (avg_price IS NOT NULL AND filled_at IS NOT NULL))
) STRICT;

CREATE INDEX IF NOT EXISTS paper_orders_open ON paper_orders (state) WHERE state = 'open';

-- The market calendar read from the broker (internal/trading/calendar.go, docs/trading.md 7 '휴장일 표
-- 갱신'): one row a market and market-local weekday (date YYYY-MM-DD), read again every day for the
-- coming 45 days. open 1 with the regular session's open_min and close_min (minutes after local
-- midnight; a KRX close is the end of the closing auction), 0 closed with both null. source names where
-- it came from ('toss'), fetched_at (Unix ms) when it was read; a later read of the date replaces the
-- row. The order sessions use the rows read within 7 days, merged with the built-in tables.
CREATE TABLE IF NOT EXISTS market_calendar (
  market     TEXT    NOT NULL CHECK (market IN ('KR', 'US')),
  date       TEXT    NOT NULL,
  open       INTEGER NOT NULL CHECK (open IN (0, 1)),
  open_min   INTEGER,
  close_min  INTEGER,
  source     TEXT    NOT NULL,
  fetched_at INTEGER NOT NULL,
  PRIMARY KEY (market, date),
  CHECK ((open = 1) = (open_min IS NOT NULL AND close_min IS NOT NULL AND open_min < close_min))
) STRICT;

-- Dated market events the server makes from a source (internal/stocks/market_events.go), kept like
-- market_calendar: today the distribution ex-dates (kind 'distribution') of the auto-trading sleeves'
-- KRX ETFs, projected from their Yahoo distribution history (source 'yahoo'). date is the market's
-- local date (YYYY-MM-DD), symbol the listing, title and detail the schedule's words, estimated 1 for a
-- projected date. fetched_at (Unix ms): the refresh that made the row; a refresh replaces every row of
-- its source. The market calendar answer and the weekly review read them beside the built-in tables.
CREATE TABLE IF NOT EXISTS market_events (
  source     TEXT    NOT NULL,
  kind       TEXT    NOT NULL CHECK (kind IN ('distribution')),
  market     TEXT    NOT NULL CHECK (market IN ('KR', 'US')),
  date       TEXT    NOT NULL,
  symbol     TEXT    NOT NULL,
  title      TEXT    NOT NULL,
  detail     TEXT    NOT NULL,
  estimated  INTEGER NOT NULL CHECK (estimated IN (0, 1)),
  fetched_at INTEGER NOT NULL,
  PRIMARY KEY (kind, market, date, symbol)
) STRICT;

-- The auto-trading stocks sleeve's candidates picked by a rule each week (internal/trading/universe.go,
-- docs/trading.md 9 '종목 자동 선정'). week: the Monday (Seoul, YYYY-MM-DD) of the trading day the pick was
-- made on; created_at Unix ms; rule the JSON of the rule's values (size, minTurnover, maxPrice, review,
-- minGrade, vetoDays, the USD/KRW it priced dollar stocks at). review_due: Unix ms until which the outside
-- reviewer may judge the week's candidates, NULL when none was asked (no reviewer, the webhook failed, no
-- candidate). closed_at: Unix ms when the pick took effect (every candidate reviewed, the review due, or
-- at once without a review); NULL while the review is open. The engine follows the newest week that took
-- effect or whose review is past due.
CREATE TABLE IF NOT EXISTS trading_universe_runs (
  week       TEXT    NOT NULL PRIMARY KEY,
  created_at INTEGER NOT NULL,
  rule       TEXT    NOT NULL CHECK (json_valid(rule)),
  review_due INTEGER,
  closed_at  INTEGER
) STRICT;

-- How the rule judged each stock of the pool (the owner's watchlist and the grade universe) in a week:
-- rank among the graded by grade then score (NULL without a grade, as are grade and score), the latest
-- close and the average traded value of the latest 20 sessions in won (0 unknown), picked 1 for the
-- first `size` that passed, and why not: 'size' (passed, beyond the size), 'price', 'turnover', 'grade',
-- 'filing' (an adverse filing within the veto days), 'fund' (its filings name no company), 'no grade',
-- 'no bars' (too few or stale bars), 'fx' (no USD/KRW for a dollar stock).
CREATE TABLE IF NOT EXISTS trading_universe_picks (
  week         TEXT    NOT NULL REFERENCES trading_universe_runs (week),
  symbol       TEXT    NOT NULL,
  market       TEXT    NOT NULL CHECK (market IN ('KR', 'US')),
  rank         INTEGER,
  grade        INTEGER,
  score        REAL,
  price_krw    REAL    NOT NULL,
  turnover_krw REAL    NOT NULL,
  picked       INTEGER NOT NULL CHECK (picked IN (0, 1)),
  why          TEXT    NOT NULL,
  PRIMARY KEY (week, symbol),
  CHECK ((picked = 1) = (why = ''))
) STRICT, WITHOUT ROWID;

-- The outside reviewer's verdict on a candidate of a week (a picked or owner-included stock): 'pass' or
-- 'hold' (taken out of that week's candidates of the books that apply the review), a one-line reason,
-- at Unix ms. A later verdict of the same week replaces it while the review is open.
CREATE TABLE IF NOT EXISTS trading_universe_reviews (
  week    TEXT    NOT NULL REFERENCES trading_universe_runs (week),
  symbol  TEXT    NOT NULL,
  verdict TEXT    NOT NULL CHECK (verdict IN ('pass', 'hold')),
  reason  TEXT    NOT NULL,
  at      INTEGER NOT NULL,
  PRIMARY KEY (week, symbol)
) STRICT, WITHOUT ROWID;

-- The owner's standing overrides of the rule (덮어쓰기): a stock always a candidate ('include') or never
-- one ('exclude'), with the reason, changed_at Unix ms. They come before the rule and the review. Each
-- change appends a trading_universe_changes row in the same transaction.
CREATE TABLE IF NOT EXISTS trading_universe_overrides (
  symbol     TEXT    NOT NULL PRIMARY KEY,
  action     TEXT    NOT NULL CHECK (action IN ('include', 'exclude')),
  reason     TEXT    NOT NULL,
  changed_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

-- The audit of the overrides: at Unix ms, the stock, what was set ('clear' dropped the override), the
-- reason, and the owner's account and tailnet login reference (SHA-256, as trading_audit.session).
-- Append-only.
CREATE TABLE IF NOT EXISTS trading_universe_changes (
  id      INTEGER PRIMARY KEY AUTOINCREMENT,
  at      INTEGER NOT NULL,
  symbol  TEXT    NOT NULL,
  action  TEXT    NOT NULL CHECK (action IN ('include', 'exclude', 'clear')),
  reason  TEXT    NOT NULL,
  user_id INTEGER NOT NULL,
  session BLOB    NOT NULL CHECK (length(session) = 32)
) STRICT;

CREATE TRIGGER IF NOT EXISTS trading_universe_changes_no_update
BEFORE UPDATE ON trading_universe_changes
BEGIN
  SELECT RAISE(ABORT, 'the universe audit is append-only');
END;

CREATE TRIGGER IF NOT EXISTS trading_universe_changes_no_delete
BEFORE DELETE ON trading_universe_changes
BEGIN
  SELECT RAISE(ABORT, 'the universe audit is append-only');
END;

-- The owner's Discord questions about a stock (/질문), handed to the outside reviewer's webhook, and its
-- answer: asked_at and answered_at Unix ms (NULL, with answer, until it answers). One answer each.
CREATE TABLE IF NOT EXISTS trading_questions (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  symbol      TEXT    NOT NULL,
  question    TEXT    NOT NULL,
  asked_at    INTEGER NOT NULL,
  answer      TEXT,
  answered_at INTEGER,
  CHECK ((answer IS NULL) = (answered_at IS NULL))
) STRICT;

-- One successfully delivered request. NULL request_id denotes the old inline webhook only.
-- A week freezes the candidate set including the owner's inclusions; a question already has a row.
CREATE TABLE IF NOT EXISTS trading_review_requests (
  request_id  TEXT UNIQUE CHECK (length(request_id) = 32),
  week        TEXT UNIQUE REFERENCES trading_universe_runs (week),
  candidates  TEXT CHECK (json_valid(candidates) OR candidates IS NULL),
  question_id INTEGER UNIQUE REFERENCES trading_questions (id),
  due         INTEGER NOT NULL,
  CHECK ((week IS NULL) != (question_id IS NULL)),
  CHECK ((week IS NULL) = (candidates IS NULL))
) STRICT;
