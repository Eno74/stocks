// Data model of the stocks screen (the STOCKS_OWNER_EMAIL account only).
// Spec: docs/data-model.md. Timestamps are RFC 3339 strings unless noted.

/** Currency used for a stock's prices, amounts and fees. */
export type StockCurrency = 'KRW' | 'USD';

/** Daily candles and their weekly and monthly merges. */
export type DailyInterval = 'day' | 'week' | 'month';

/** Minute candles: 1, 5 or 15 minutes of one trading date. */
export type MinuteInterval = '1m' | '5m' | '15m';

/** Aggregation interval of stock chart candles. */
export type StockInterval = DailyInterval | MinuteInterval;

/** Supported domestic and US market indices. */
export type MarketIndexCode = 'KOSPI' | 'KOSDAQ' | 'SPX' | 'COMP' | 'DJI';

/** Latest stock price with nullable previous-close changes in percent. */
export interface StockQuote {
  symbol: string;
  name: string;
  market: string;
  currency: StockCurrency;
  price: number;
  previousClose: number | null;
  change: number | null;
  changeRate: number | null;
  at: string | null;
}

/**
 * OHLCV candle dated by the market's local trading day. A minute candle also has `at`, its start
 * (RFC 3339); a US trading date runs from 20:00 New York time the day before.
 */
export interface StockCandle {
  date: string;
  at?: string;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
}

/**
 * How GET /api/stocks/live updates a symbol: 'live' from the Toss trade stream, 'delayed' from a stream
 * whose trades arrive 30 s or more late, 'poll' from REST prices every 10 s (beyond the stream's
 * 100 symbols, a symbol Toss refused, or while the stream is down).
 */
export type LiveMode = 'live' | 'delayed' | 'poll';

/** `status` event: each asked symbol's mode, and the median lag in seconds of each delayed market. */
export interface LiveStatus {
  symbols: Record<string, LiveMode>;
  delaySeconds: Partial<Record<'KR' | 'US', number>>;
}

/**
 * One entry of a `ticks` event: a symbol's newest trade (or polled price) and its time (RFC 3339).
 * `volume` is that trade's quantity; a polled price has none.
 */
export interface LiveTick {
  symbol: string;
  price: number;
  volume?: number;
  at: string;
}

/** Listed stock matching a symbol or company-name search. */
export interface StockSearchResult {
  symbol: string;
  name: string;
  market: string;
}

/** GET /api/stocks/fx: the current Toss USD/KRW mid rate; null without Toss or when its last fetch failed. */
export interface StockFx {
  usdKrw: number | null;
}

/** Latest index value with an independent integration error. */
export interface MarketIndex {
  code: MarketIndexCode;
  name: string;
  value: number | null;
  change: number | null;
  changeRate: number | null;
  at: string | null;
  error: 'not-configured' | 'upstream' | null;
  /** Collected daily closes of about the last three months, oldest first; empty without a candle source. */
  history: IndexClose[];
}

/** One point of an index sparkline. */
export interface IndexClose {
  date: string;
  close: number;
}

/** Kind of a per-symbol event: earnings release, dividend record date, or lock-up release. */
export type StockEventKind = 'earnings' | 'dividend' | 'lockup';

/** Upstream of stock events; 'toss' estimates US lock-ups from the listing date. */
export type StockEventSourceId = 'edgar' | 'alphavantage' | 'dart' | 'datagokr' | 'toss';

/** One dated event of a tracked symbol. `date` is the market-local date (Seoul or New York). */
export interface StockEvent {
  symbol: string;
  name: string;
  kind: StockEventKind;
  date: string;
  /** Projected from past reports or rules, not announced. */
  estimated: boolean;
  /** Earnings only: before the open or after the close. */
  timing: 'pre' | 'post' | null;
  /** Dividend per share in the symbol's currency. */
  amount: number | null;
  /** US ex-dividend date. */
  exDate: string | null;
  /** Shares released from lock-up. */
  shares: number | null;
  source: StockEventSourceId;
}

/** State of one upstream: 'unconfigured' means its server key is not set. */
export interface StockEventSource {
  id: StockEventSourceId;
  status: 'ok' | 'unconfigured' | 'pending' | 'failed';
  updatedAt: string | null;
}

/** Events of the account's watchlist, by date, and the state of every source. */
export interface StockEventList {
  events: StockEvent[];
  sources: StockEventSource[];
}

/** A trading day whose regular session is not the usual one, on its market's wall clock (HH:MM; a KRX close ends the closing auction). */
export interface MarketSpecialHour {
  date: string;
  open: string;
  close: string;
}

/** A closed weekday and its holiday name from the server's built-in tables; null for a closure only the broker's calendar has. */
export interface MarketClosedDay {
  date: string;
  name: string | null;
}

/**
 * One market's calendar as the server's order sessions use it: the closed weekdays and the days of special
 * hours from `from` through `to` (market-local dates), merged from the broker's calendar and the built-in
 * tables. `source` and `fetchedAt` name the broker calendar in use, null when the tables answer alone.
 */
export interface MarketCalendarMarket {
  market: 'KR' | 'US';
  from: string;
  to: string;
  closed: MarketClosedDay[];
  hours: MarketSpecialHour[];
  source: string | null;
  fetchedAt: string | null;
}

/**
 * A dated market event the server stores (internal/stocks/market_events.go): today the auto-trading
 * ETFs' projected distribution ex-dates. `date` is the market's local date; `estimated` marks a
 * projection; `source` and `fetchedAt` name the refresh that made it.
 */
export interface MarketCalendarEvent {
  date: string;
  market: 'KR' | 'US';
  kind: 'distribution';
  symbol: string;
  title: string;
  detail: string;
  estimated: boolean;
  source: string;
  fetchedAt: string;
}

/** GET /api/stocks/market-calendar. */
export interface MarketCalendar {
  markets: MarketCalendarMarket[];
  events: MarketCalendarEvent[];
}

/**
 * A domestic ETF's market price against its NAV per share (GET /api/stocks/etf-premium, KIS ETF/ETN
 * 현재가): `navKind` 'inav' is the exchange's intraday estimate read in the regular session, 'nav' the
 * latest one read outside it. `premium` and `trackingError` are percentages; null fields KIS did not give.
 */
export interface EtfPremium {
  symbol: string;
  at: string;
  navKind: 'inav' | 'nav';
  price: number;
  nav: number;
  premium: number;
  prevNav: number | null;
  trackingError: number | null;
}

/** GET /api/stocks/etf-premium: `configured` false without KIS keys; `etf` whether Toss lists the symbol as a domestic ETF. */
export interface EtfPremiumAnswer {
  symbol: string;
  configured: boolean;
  etf: boolean;
  premium: EtfPremium | null;
}

/** FRED series behind the market weather: 10Y−2Y curve, high-yield spread, VIX and the US 10-year yield. */
export type MarketSignalId = 'curve' | 'highYield' | 'vix' | 'us10y';

/** One daily FRED observation; `date` is the US date. */
export interface MarketPoint {
  date: string;
  value: number;
}

/** One risk signal. `value`, `date`, `change` and `risk` are null before the series is stored. */
export interface MarketWeatherSignal {
  id: MarketSignalId;
  /** FRED series id, e.g. `T10Y2Y`. */
  series: string;
  /** Percent (curve, spread, yield) or index points (VIX). */
  value: number | null;
  date: string | null;
  /** Change against the last observation at least 30 days before `date`. */
  change: number | null;
  /** Risk when curve < threshold, spread or VIX > threshold, or the 10-year `change` ≥ threshold. */
  threshold: number;
  risk: boolean | null;
  /** The last 92 days up to `date`, oldest first. */
  history: MarketPoint[];
}

/** 'clear' 0 risks, 'partly-cloudy' 1, 'rain' 2+; null unless every signal has a value. */
export type MarketWeatherKind = 'clear' | 'partly-cloudy' | 'rain';

/** GET /api/stocks/market-weather. `status` 'unconfigured': the server has no FRED_API_KEY. */
export interface MarketWeather {
  status: 'ok' | 'unconfigured' | 'pending' | 'failed';
  weather: MarketWeatherKind | null;
  risks: number;
  /** Oldest series fetch (RFC 3339); null until every series is stored. */
  updatedAt: string | null;
  /** Always the four signals in `MarketSignalId` order. */
  signals: MarketWeatherSignal[];
}

/** An index against its 200-day average: 'hot' over 10% above, 'below' under it, 'normal' between, bounds included. */
export type MarketLevelState = 'hot' | 'normal' | 'below';

/** Past month ends whose next year is over: `periods` counts those a year or more apart; rates are fractions. */
export interface LevelSample {
  months: number;
  periods: number;
  mean: number | null;
  up: number | null;
}

export interface LevelPath {
  yearly: number | null;
  drawdown: number | null;
}

/** After past month ends: in the state of now (`same`) and all; out of the index in cash after each such month end (`sold`), or always in it. */
export interface LevelPast {
  /** First judged month, YYYY-MM; `through` is the newest close of the history. */
  from: string;
  through: string;
  dividends: boolean;
  same: LevelSample;
  all: LevelSample;
  sold: LevelPath;
  held: LevelPath;
}

export interface MarketLevel {
  code: 'SPX' | 'KOSPI';
  /** The newest stored close; null without one. */
  date: string | null;
  /** null while fewer than `averageDays` closes are stored (`days` are). */
  state: MarketLevelState | null;
  gap: number | null;
  yearReturn: number | null;
  days: number;
  /** 'pending': no long history stored yet; 'failed': the last fetch failed, the stored one is still served. */
  pastStatus: 'ok' | 'pending' | 'failed';
  past: LevelPast | null;
}

/** GET /api/stocks/market-level: shown only, the trading engine does not read it. Rates are fractions. */
export interface MarketLevels {
  averageDays: number;
  overheat: number;
  /** S&P 500, then KOSPI. */
  indices: MarketLevel[];
}

/** Sources of the auxiliary sentiment indicators (#24), each with its own key and status. */
export type SentimentSourceId = 'datagokr-options' | 'datagokr-index' | 'kis' | 'fred' | 'ecos';

/**
 * 'unconfigured': the server has no key for it; 'unregistered': data.go.kr 활용신청 is not approved yet;
 * 'pending': not fetched since the server started and nothing stored; 'failed': the last run failed
 * (stored points are still served).
 */
export type SentimentStatus = 'ok' | 'unconfigured' | 'unregistered' | 'pending' | 'failed';

export interface SentimentSource {
  id: SentimentSourceId;
  status: SentimentStatus;
  /** Last successful fetch since the server started (RFC 3339). */
  updatedAt: string | null;
}

/**
 * putCallVolume/putCallOpenInterest: KOSPI200 regular option put ÷ call (data.go.kr, a business day late);
 * vkospi; atmIv: KOSPI200 front-month at-the-money implied volatility (KIS, same day); vxn: Cboe Nasdaq-100
 * volatility; dram/flash: ECOS producer price index (2020=100, monthly, dated the 1st); stockIv: Cboe
 * single-stock volatility of `symbol`.
 */
export type SentimentIndicatorId =
  | 'putCallVolume' | 'putCallOpenInterest' | 'vkospi' | 'atmIv' | 'vxn' | 'dram' | 'flash' | 'stockIv';

export interface SentimentIndicator {
  id: SentimentIndicatorId;
  source: SentimentSourceId;
  series: string;
  /** Set for 'stockIv'. */
  symbol: string | null;
  /** Stored points, oldest first: the last 92 days (about 15 months for dram/flash); the newest is the value. */
  history: MarketPoint[];
}

/** GET /api/stocks/sentiment: auxiliary indicators only, never part of the grades. */
export interface MarketSentiment {
  sources: SentimentSource[];
  /** The fixed indicators in order, then 'stockIv' for each tracked US symbol Cboe covers. */
  indicators: SentimentIndicator[];
}

/** Sources of the market flows, each with its own key and status (statuses as SentimentStatus). */
export type MarketFlowSourceId = 'kis' | 'toss' | 'kofia' | 'fred' | 'yahoo';

export interface MarketFlowSource {
  id: MarketFlowSourceId;
  status: SentimentStatus;
  /** Last successful fetch since the server started (RFC 3339). */
  updatedAt: string | null;
}

/** Toss's investor types, then its seven kinds of institutions. */
export type InvestorKind =
  | 'individual' | 'foreigner' | 'institution' | 'otherCorporation'
  | 'pensionFund' | 'financialInvestment' | 'trust' | 'privateEquityFund' | 'insurance' | 'bank' | 'otherFinancialInstitution';

/**
 * Investor kinds: net buy KRW by market (Toss); programArbitrage/programNonArbitrage: program net buy KRW
 * by market (KIS); futures*: KOSPI200 futures open interest (contracts, all months and the front one),
 * market and theoretical basis (points) and the gap to the theoretical price (%), a snapshot after the
 * close (KIS); creditLoan: margin loan balance KRW, whole market ('') and by market; investorDeposit,
 * unsettled (위탁매매 미수금), forcedSale (반대매매) in KRW and forcedSaleShare (% of unsettled) from KOFIA,
 * a business day late; dxy: ICE dollar index (Yahoo); dollarBroad: the Fed's broad dollar index (FRED);
 * etfShares/etfFlow: an ETF's listed shares and estimated net creation in KRW (KIS).
 */
export type MarketFlowId =
  | InvestorKind | 'programArbitrage' | 'programNonArbitrage'
  | 'futuresOpenInterest' | 'futuresFrontOpenInterest' | 'futuresBasis' | 'futuresTheoreticalBasis' | 'futuresGap'
  | 'creditLoan' | 'investorDeposit' | 'unsettled' | 'forcedSale' | 'forcedSaleShare' | 'dxy' | 'dollarBroad'
  | 'etfShares' | 'etfFlow';

export type FlowMarket = 'KOSPI' | 'KOSDAQ';

export interface MarketFlowSeries {
  id: MarketFlowId;
  /** '' for a series of the whole market or of none. */
  market: FlowMarket | '';
  /** Set for 'etfShares' and 'etfFlow'. */
  symbol: string | null;
  name: string | null;
  source: MarketFlowSourceId;
  /** When the newest point was stored (RFC 3339); a point of today stored in the session is provisional. */
  updatedAt: string | null;
  /** Stored points of the last 92 days, oldest first. */
  history: MarketPoint[];
}

/** GET /api/stocks/market-flows: shown only, neither the grades nor the trading engine read them. */
export interface MarketFlows {
  sources: MarketFlowSource[];
  series: MarketFlowSeries[];
}

/** One KIS headline: title, press and time only (KIS gives no article link). `at` is RFC 3339. */
export interface StockNewsItem {
  id: string;
  symbol: string;
  name: string;
  title: string;
  press: string;
  at: string;
}

/**
 * GET /api/stocks/news. `configured`: the server has a KIS key. `tracked`: the session account tracks the
 * asked symbol (true for the account-wide list). `fetchedAt`: oldest last fetch of the listed symbols.
 */
export interface StockNewsList {
  configured: boolean;
  tracked: boolean;
  fetchedAt: string | null;
  items: StockNewsItem[];
}

/**
 * One watchlist symbol's stored figures (GET /api/stocks/watchlist/figures). `marketCap` is the newest
 * fundamentals snapshot's price × shares in `currency` as of `capDate` (both null without one); `closes`
 * are the stored daily closes from one month before the newest one, oldest first.
 */
export interface WatchFigures {
  symbol: string;
  currency: StockCurrency;
  marketCap: number | null;
  capDate: string | null;
  closes: MarketPoint[];
}

/** GET /api/stocks/watchlist/figures in watchlist order; `configured`: the server has the KIS key the caps come from. */
export interface WatchlistFigures {
  configured: boolean;
  items: WatchFigures[];
}

/**
 * One new item of a watchlist symbol: a filing (`filing`), or the broker opinion and target price changes
 * of one Seoul date (`report` the first by broker, `changes` how many). `date` is the filing's
 * market-local date or the changes' date.
 */
export type RecentFiling = { symbol: string; name: string; date: string } & (
  | { filing: StockDisclosure; report: null; changes: 0 }
  | { filing: null; report: ConsensusChange; changes: number }
);

/**
 * GET /api/stocks/recent-filings: the watchlist's filings and days of broker report changes of the last
 * 7 days, newest first, all of them. `dart`: domestic filings are read (DART key set); `consensus`: the
 * server collects broker reports (KIS key).
 */
export interface RecentFilings {
  dart: boolean;
  consensus: boolean;
  items: RecentFiling[];
}

/** Timeline group of a filing: results releases, periodic reports, other current reports, ownership, the rest. */
export type StockDisclosureKind = 'earnings' | 'periodic' | 'current' | 'ownership' | 'other';

/**
 * One filing or earnings release of the disclosure timeline. `date` is the market-local date it became
 * public; `at` is the RFC 3339 acceptance time when the source gives one (EDGAR), null for DART and for
 * upcoming releases. `url` is the original filing. `estimated`: an upcoming release projected from last
 * year's, not announced. `timing`: before the open or after the close, when known. `important`: a filing
 * of the types that a watchlist symbol's Discord alert reports right away (docs/discord-summary.md).
 */
export interface StockDisclosure {
  id: string;
  date: string;
  at: string | null;
  kind: StockDisclosureKind;
  title: string;
  form: string;
  url: string | null;
  estimated: boolean;
  timing: 'pre' | 'post' | null;
  source: 'dart' | 'edgar' | 'alphavantage';
  important: boolean;
}

/**
 * GET /api/stocks/disclosures. `status`: 'failed' (the last fetch failed; `items` are the copy of
 * `fetchedAt`), 'unconfigured' (no DART key), 'nofiler' (the source lists no company under the symbol).
 * Items newest first.
 */
export interface StockDisclosureList {
  symbol: string;
  source: 'dart' | 'edgar';
  status: 'ok' | 'failed' | 'unconfigured' | 'nofiler';
  fetchedAt: string | null;
  items: StockDisclosure[];
}

/** A filing an AI summary covers, as the timeline listed it then; `url` opens the original. */
export interface DigestFiling {
  id: string;
  date: string;
  title: string;
  form: string;
  url: string | null;
}

/**
 * One AI summary: at most three lines `model` (DeepSeek) wrote from the titles of `filings` on the
 * daily run of `date` (Seoul); `createdAt` is its RFC 3339 time.
 */
export interface StockFilingDigest {
  date: string;
  createdAt: string;
  model: string;
  lines: string[];
  filings: DigestFiling[];
}

/**
 * GET /api/stocks/filing-digests, newest first. `status`: 'unconfigured' when the server has no DeepSeek
 * key (no new summaries; stored ones still come). `covered`: the daily run summarizes this symbol (the
 * head of the watchlist; a domestic one also needs the DART key).
 */
export interface StockFilingDigests {
  symbol: string;
  status: 'ok' | 'unconfigured';
  covered: boolean;
  items: StockFilingDigest[];
}

/** The index a symbol's post-earnings moves are compared with: KOSPI, KOSDAQ (a KOSDAQ listing) or the S&P 500 (US). */
export type ReactionIndex = 'KOSPI' | 'KOSDAQ' | 'SPX';

/**
 * The move from a release's base close to the close of one horizon's session on `date`, as ratios
 * (0.012 = 1.2%). `index` is the compared index over the same two dates, `excess` = `change` − `index`;
 * both null without the two index closes.
 */
export interface ReactionMove {
  date: string;
  change: number;
  index: number | null;
  excess: number | null;
}

/**
 * One past earnings release. A release before the open, during the session or at an unknown time (DART)
 * is first traded on `date`, one after the close (`timing: 'post'`) on the next session; `base` is the
 * close before that session (null: no stored close near the release). `prices`: Yahoo adjusted closes
 * or the stored Toss closes. `moves` has one entry per horizon, null until that session's close is stored.
 */
export interface EarningsReaction {
  date: string;
  timing: 'pre' | 'post' | null;
  source: 'dart' | 'edgar' | 'alphavantage';
  base: string | null;
  prices: 'yahoo' | 'toss' | null;
  moves: (ReactionMove | null)[];
}

/**
 * One horizon over the measured releases: `count` measured, `up` of them higher; mean, median and mean
 * absolute move (ratios, null when `count` is 0); `excessCount` with the index move, `beat` of them above it.
 */
export interface ReactionStat {
  days: number;
  count: number;
  up: number;
  mean: number | null;
  median: number | null;
  meanAbs: number | null;
  excessCount: number;
  beat: number;
  meanExcess: number | null;
}

/**
 * GET /api/stocks/earnings-reaction: the price reaction after each past release of the disclosure
 * timeline (`source`, `status` as there), newest first, and per-horizon stats. `horizons` are trading days.
 */
export interface StockEarningsReactions {
  symbol: string;
  source: 'dart' | 'edgar';
  status: StockDisclosureList['status'];
  index: ReactionIndex;
  horizons: number[];
  releases: EarningsReaction[];
  stats: ReactionStat[];
}

/**
 * One reported quarter of a US stock: `quarter` is the fiscal quarter end, `date` the report date. `estimate`
 * is Alpha Vantage's mean analyst EPS estimate, `reported` its record of the EPS as announced (usually
 * adjusted); `actual` is the GAAP EPS filed with SEC (on today's share basis), `actualDerived` for a fourth
 * quarter taken as the year less nine months. Surprises are (EPS − estimate) / |estimate| (0.05 = 5% above).
 */
export interface EarningsSurprise {
  quarter: string;
  date: string | null;
  timing: 'pre' | 'post' | null;
  estimate: number | null;
  reported: number | null;
  reportedSurprise: number | null;
  actual: number | null;
  actualDerived: boolean;
  actualFiled: string | null;
  actualSurprise: number | null;
}

/** The newest eight quarters on one basis: GAAP (`actual`) or adjusted (`reported`). Mean and median are ratios. */
export interface SurpriseStat {
  basis: 'gaap' | 'adjusted';
  count: number;
  beat: number;
  miss: number;
  mean: number | null;
  median: number | null;
}

/**
 * GET /api/stocks/earnings-surprise. `covered`: a US symbol (Alpha Vantage has no estimates for domestic
 * ones). `tracked` false: not on the watchlist, nothing fetched. `status`: 'pending' (not fetched yet),
 * 'failed' (the last fetch failed; quarters are the stored ones), 'unconfigured' (no Alpha Vantage key).
 * `quarters` newest first; `stats` GAAP then adjusted.
 */
export interface StockEarningsSurprise {
  symbol: string;
  covered: boolean;
  tracked: boolean;
  status: 'ok' | 'pending' | 'failed' | 'unconfigured';
  estimatesAt: string | null;
  actualsAt: string | null;
  quarters: EarningsSurprise[];
  stats: SurpriseStat[];
}

/** The multiples of the valuation bands, in answer order. */
export type ValuationMetricId = 'per' | 'pbr' | 'psr' | 'evEbitda';

/**
 * Why a multiple is null: no figures, a loss (PER, EV/EBITDA), negative equity (PBR), or cash above
 * market cap and debt (EV/EBITDA).
 */
export type ValuationMissing = 'no-data' | 'deficit' | 'impaired' | 'negative-ev';

/**
 * One multiple over the `years` before the answer's date: `days` trading days with a value from `from`
 * on; percentiles and `rank` (where the current value lies among those days, 0 lowest, 1 highest) are
 * null below about a year of days or without a current value.
 */
export interface ValuationBand {
  years: number;
  from: string | null;
  days: number;
  p10: number | null;
  p25: number | null;
  p50: number | null;
  p75: number | null;
  p90: number | null;
  rank: number | null;
}

/** A multiple on the answer's date with its five- and ten-year bands. */
export interface ValuationMetric {
  id: ValuationMetricId;
  current: number | null;
  missing: ValuationMissing | null;
  bands: ValuationBand[];
}

/** The multiples of one trading day (each month's last). */
export interface ValuationPoint {
  date: string;
  per: number | null;
  pbr: number | null;
  psr: number | null;
  evEbitda: number | null;
}

/**
 * One stored fiscal quarter as filed: revenue, operating income and net income (owners of the parent)
 * over the trailing twelve months to `end`, and equity (owners of the parent) at `end`; null where the
 * filing did not give it. In the stock's currency.
 */
export interface ValuationStatement {
  end: string;
  filed: string;
  revenue: number | null;
  operatingIncome: number | null;
  netIncome: number | null;
  equity: number | null;
}

/**
 * GET /api/stocks/valuation. `tracked` false: not on the watchlist, nothing fetched. `status`: 'pending'
 * (statements not fetched yet), 'failed' (the last fetch failed; stored quarters used), 'unconfigured'
 * (a domestic symbol without the DART key). `source` reads the statements: 'edgar' (US) or 'dart'.
 * `date` is the newest stored close (`priceSource` 'yahoo' or 'toss'), `quarter` the fiscal quarter
 * that values it (its end and filing date). `series` holds each month's last trading day, oldest first.
 * `statements` are the newest 16 stored quarters, oldest first.
 */
export interface StockValuation {
  symbol: string;
  currency: StockCurrency;
  tracked: boolean;
  status: 'ok' | 'pending' | 'failed' | 'unconfigured';
  source: 'edgar' | 'dart';
  fetchedAt: string | null;
  quarters: number;
  priceSource: 'yahoo' | 'toss' | null;
  date: string | null;
  quarter: { end: string; filed: string } | null;
  metrics: ValuationMetric[];
  series: ValuationPoint[];
  statements: ValuationStatement[];
}

/**
 * One New York trading day of a US symbol's option metrics, from the closing option quotes (Yahoo).
 * `price`: the close. `iv`: 30-day at-the-money implied volatility, annualized (0.25 = 25%). `skew`: 25-delta
 * put minus 25-delta call volatility at 30 days (0.04 = 4 points), null when a wing is not priced.
 * `earningsDate`: the next earnings date within 90 days, null without one; `earningsEstimated` as Yahoo marks it.
 * `move`: the at-the-money straddle of `moveExpiry` (the first expiry after the earnings date) over the
 * forward (0.06 = ±6%), null without a priced straddle.
 */
export interface OptionSnapshot {
  date: string;
  price: number;
  iv: number;
  skew: number | null;
  earningsDate: string | null;
  earningsEstimated: boolean;
  move: number | null;
  moveExpiry: string | null;
}

/**
 * GET /api/stocks/options: a symbol's stored option metrics of the last year, oldest first. `covered`: a US
 * symbol (domestic ones are not collected); `tracked`: on the watchlist, which is what gets collected.
 */
export interface StockOptions {
  symbol: string;
  covered: boolean;
  tracked: boolean;
  snapshots: OptionSnapshot[];
}

/** The filing an insider trade comes from: SEC Form 4, DART 임원ㆍ주요주주 소유상황보고서 or 대량보유상황보고서. */
export type InsiderForm = '4' | 'elestock' | 'majorstock';

/**
 * One trade of an insider or major holder. `date` is the trade date, `filed` the filing date. `code` is the
 * Form 4 transaction code (P, S, A, M, F, G …) or DART's 보고사유 without its sign (장내매수 …); '' when the
 * DART filing had no detail table and the trade is its net change on the filing date. `openMarket`: an
 * open-market purchase or sale, the trades the summaries count. `shares` is positive; `price` (per share, the
 * stock's currency) and `ownedAfter` are null when the filing gives none. `plan`: a Rule 10b5-1 plan trade
 * (Form 4). `url` is the filing, '' when there is none (demo).
 */
export interface StockInsiderTrade {
  filingId: string;
  form: InsiderForm;
  filed: string;
  date: string;
  name: string;
  role: string;
  side: 'buy' | 'sell';
  code: string;
  openMarket: boolean;
  shares: number;
  price: number | null;
  ownedAfter: number | null;
  plan: boolean;
  url: string;
}

/**
 * The open-market trades of the last `days` days: counts, distinct people, shares, and values (shares × price
 * over the priced trades; `unpriced` trades have no price).
 */
export interface InsiderSummary {
  days: number;
  buys: number;
  sells: number;
  buyers: number;
  sellers: number;
  boughtShares: number;
  soldShares: number;
  boughtValue: number;
  soldValue: number;
  unpriced: number;
}

/**
 * GET /api/stocks/insiders. `tracked` false: not on the watchlist, nothing fetched. `status`: 'pending' (the
 * first fetch has not finished), 'failed' (the last fetch failed; trades are the stored ones), 'unconfigured'
 * (no DART key), 'nofiler' (the source lists no company under the symbol). `pending` filings of the last year
 * are not read yet. `summaries` are 90 and 365 days; `trades` newest first, at most 200.
 */
export interface StockInsiderTrades {
  symbol: string;
  source: 'dart' | 'edgar';
  currency: StockCurrency;
  tracked: boolean;
  status: 'ok' | 'pending' | 'failed' | 'unconfigured' | 'nofiler';
  fetchedAt: string | null;
  pending: number;
  summaries: InsiderSummary[];
  trades: StockInsiderTrade[];
}

/**
 * One reported 13F quarter of a manager: `period` the quarter end, `filed` the report's filing date,
 * `amendedAt` the last amendment applied (restated or added holdings), null when none. `value` is the
 * dollar total of the positions, `positions` their count; `url` the filing index ('' in the demo).
 */
export interface InstitutionQuarter {
  period: string;
  filed: string;
  amendedAt: string | null;
  value: number;
  positions: number;
  url: string;
}

/** How a position's shares moved against the quarter before; '' when there is no quarter before. */
export type InstitutionChange = 'new' | 'added' | 'reduced' | 'same' | 'exited' | '';

/**
 * One 13F position (a security and option side). `symbols` are the watchlist symbols matched to the issuer
 * by name. `rank`, `shares` and `value` (dollars) are of the latest quarter (0 for one sold out); `weights`
 * follow the manager's quarters, null where the position was not held. `prevShares` is the quarter
 * before's count, null when it was not held or there is none.
 */
export interface InstitutionHolding {
  issuer: string;
  class: string;
  cusip: string;
  putCall: '' | 'put' | 'call';
  symbols: string[];
  rank: number;
  shares: number;
  shareType: 'SH' | 'PRN';
  value: number;
  weights: (number | null)[];
  prevShares: number | null;
  change: InstitutionChange;
}

/**
 * A followed manager. `status`: 'pending' (the first fetch has not finished), 'failed' (the last fetch
 * failed; quarters are the stored ones), 'nofilings' (SEC lists no 13F report under the CIK). `pending`
 * filings are not read yet. `quarters` newest first, at most four; `nextPeriod` is the quarter after the
 * latest and `nextDue` the day its report is due (45 days after it ends). `holdings` are the latest
 * quarter's 25 largest and every watchlist one, by value; `exited` the ones sold out since the quarter
 * before (the 10 largest and every watchlist one).
 */
export interface InstitutionManager {
  cik: number;
  name: string;
  status: 'ok' | 'pending' | 'failed' | 'nofilings';
  fetchedAt: string | null;
  pending: number;
  nextPeriod: string | null;
  nextDue: string | null;
  quarters: InstitutionQuarter[];
  holdings: InstitutionHolding[];
  exited: InstitutionHolding[];
}

/**
 * GET /api/stocks/institutions. `configured` false: STOCKS_13F_MANAGERS is set empty. `matched` false: SEC's
 * company names are not loaded yet, so no position carries a symbol.
 */
export interface StockInstitutions {
  configured: boolean;
  matched: boolean;
  managers: InstitutionManager[];
}

/** Normalized broker investment opinion, most negative first. */
export type StockOpinion = 'strong-sell' | 'sell' | 'hold' | 'buy' | 'strong-buy';

/** One broker's latest opinion and target price in the stock's currency; `reportDate` is that report's date. */
export interface BrokerConsensus {
  broker: string;
  opinion: StockOpinion | null;
  targetPrice: number | null;
  reportDate: string | null;
}

/** Broker consensus of one stock on one Seoul date; `targetPrice` is the mean broker target. */
export interface ConsensusSnapshot {
  date: string;
  source: string;
  opinion: StockOpinion | null;
  targetPrice: number | null;
  eps12m: number | null;
  brokers: BrokerConsensus[];
}

/** One stored 12-month forward EPS estimate. */
export interface ConsensusPoint {
  date: string;
  value: number;
}

/** A move against the previous snapshot; `broker` null is the consensus itself. */
export type ConsensusChange = { date: string; broker: string | null; direction: 'up' | 'down' } & (
  | { field: 'opinion'; from: StockOpinion; to: StockOpinion }
  | { field: 'target' | 'eps'; from: number; to: number }
);

/**
 * Stored consensus of a stock: newest snapshot, EPS history (oldest first) and changes (newest first).
 * `covered` is whether the configured source serves this stock's market at all.
 */
export interface StockConsensus {
  symbol: string;
  currency: StockCurrency;
  configured: boolean;
  covered: boolean;
  latest: ConsensusSnapshot | null;
  epsHistory: ConsensusPoint[];
  changes: ConsensusChange[];
}

/** Five-step grade: +2 favorable to -2 unfavorable. */
export type StockGradeValue = -2 | -1 | 0 | 1 | 2;

/** Grade factors in display order. */
export type GradeFactorId = 'momentum' | 'revision' | 'value' | 'quality' | 'flow';

/**
 * `peers`: ranked among the account's tracked symbols; `universe`: among the grade universe of the
 * symbol's market (122 domestic large caps or the S&P 100) with the account's symbols there, for an
 * account tracking fewer than 10; `history`: against the symbol's own past year.
 */
export type GradeBasis = 'peers' | 'history' | 'universe';

/**
 * Inputs behind a factor, as fractions (0.12 = 12%); `eps12m` (consensus 12-month forward) and
 * `epsTrailing` (fundamentals) are in the stock's currency, `roe` is a fraction. `netBuy20d` and
 * `netBuy5d` are the foreign and institutional net buying over the 20 and 5 trading days before the
 * graded day, as fractions of the traded value (domestic stocks). `shortShare20d` and `shortShare5d`
 * are the US stand-in: the FINRA short volume share of the off-exchange volume over the same days.
 */
export type GradeMetric =
  | 'return12m1m' | 'earningsYield' | 'eps12m' | 'epsTrailing' | 'roe'
  | 'epsRevision' | 'targetRevision' | 'netBuy20d' | 'netBuy5d' | 'shortShare20d' | 'shortShare5d';

/**
 * One factor of a grade. `graded`: the grade averages it, in equal weights with the other graded ones
 * (momentum alone in both markets since grade model 7); a factor that is not is ranked the
 * same way and shown as reference. `ok` has a percentile (1 = most favorable) and its basis;
 * `accumulating`: still building up, `remaining` more days to the next requirement, which `waitFor`
 * names (`history`: own past values to rank against, trading days; `input`: the input history the value
 * needs, calendar days of consensus for revision, trading days otherwise); `no-data`: this symbol lacks
 * it that day; `no-source`: the server has no feed for it (revision of a US stock before its estimates).
 */
export interface GradeFactor {
  id: GradeFactorId;
  graded: boolean;
  status: 'ok' | 'accumulating' | 'no-data' | 'no-source';
  percentile: number | null;
  basis: GradeBasis | null;
  metrics: Partial<Record<GradeMetric, number>>;
  /** Days still needed when `accumulating`, else null. */
  remaining: number | null;
  /** What an `accumulating` factor waits for, else null. */
  waitFor: 'history' | 'input' | null;
}

/** The grade of one trading day. */
export interface GradePoint {
  date: string;
  grade: StockGradeValue;
}

/**
 * Newest grade of one symbol. `score` (0..1, 1 best) is the rank of the graded factors' mean;
 * `rank` (1 best) and `count` are among the peers, or `count` own past days for basis `history`.
 * `nextUp` is the score that reaches the next grade, `fallBelow` the score under which this one
 * drops (null at the ends). `direction` compares with `monthAgo`, the grade 30 days earlier.
 * `preview`: computed on request for a symbol the account does not track, against its tracked ones
 * (counted in `count` with it): newest day only, no hysteresis (`fallBelow` is the band's lower bound),
 * no `monthAgo` and no history. `strong`: a US score of 0.95 or more (the top 5%), the only part of
 * the US momentum score the ten-year backtest found clearly ahead of holding; never set for domestic grades.
 */
export interface StockGrade {
  symbol: string;
  date: string;
  grade: StockGradeValue;
  score: number;
  basis: GradeBasis;
  rank: number | null;
  count: number;
  nextUp: number | null;
  fallBelow: number | null;
  monthAgo: GradePoint | null;
  direction: 'up' | 'down' | 'same' | null;
  factors: GradeFactor[];
  strong: boolean;
  preview: boolean;
}

/** One symbol's grade; null when it has none (too few candles). */
export interface StockGradeOne {
  symbol: string;
  grade: StockGrade | null;
}

/** Newest grades of the account's tracked symbols, best first. */
export interface StockGradeList {
  grades: StockGrade[];
}

/** Stored grades of one symbol over the last six months, oldest first. */
export interface StockGradeHistory {
  symbol: string;
  points: GradePoint[];
}

/** Figures of a fundamentals snapshot; each null one has its reason in `missing`. */
export type FundamentalField =
  | 'price' | 'shares' | 'marketCap' | 'eps' | 'bps' | 'dps'
  | 'per' | 'pbr' | 'dividendYield' | 'roe' | 'foreignRate';

/**
 * Why a fundamentals figure is null: the source's key is not set, the source does not list the stock,
 * the market has no such figure (US foreign ownership), the source has no figure for the stock,
 * EPS at or below zero (no PER), BPS at or below zero (no PBR or ROE), or the source failed.
 */
export type FundamentalReason =
  | 'not-configured' | 'not-covered' | 'not-applicable' | 'no-data' | 'deficit' | 'impaired' | 'upstream';

/**
 * Stored fundamentals of one stock on one Seoul date, in its currency. `dividendYield`, `roe` and
 * `foreignRate` are percentages. `period` is the fiscal year of the DART business report (KR).
 */
export interface FundamentalsSnapshot {
  date: string;
  currency: StockCurrency;
  price: number | null;
  shares: number | null;
  marketCap: number | null;
  eps: number | null;
  bps: number | null;
  dps: number | null;
  per: number | null;
  pbr: number | null;
  dividendYield: number | null;
  roe: number | null;
  foreignRate: number | null;
  period: string | null;
  quoteSource: string;
  /** Source of EPS, BPS and dividend per share: `dart` (KR) or `kis` (US). */
  statementSource: string | null;
  /** Source of the dividend per share: `statementSource`, or `yahoo` (US, its distributions of the last year). */
  dividendSource: string | null;
  /**
   * US: end of the four quarters whose net income in the SEC filings says whether `eps` is a loss (the quote
   * source leaves the minus out); null when SEC has none, or not yet, so a loss may stand as a profit.
   */
  incomeEnd: string | null;
  missing: Partial<Record<FundamentalField, FundamentalReason>>;
}

/** Stored fundamentals of a stock; `tracked` is whether the account watches or holds it. */
export interface StockFundamentals {
  symbol: string;
  currency: StockCurrency;
  configured: boolean;
  tracked: boolean;
  latest: FundamentalsSnapshot | null;
}

/**
 * Net buying of the seven kinds of institutions KRX reports, in KRW: 연기금 등, 금융투자, 투신, 사모,
 * 보험, 은행, 기타금융.
 */
export interface InstitutionFlows {
  pension: number;
  financialInvestment: number;
  trust: number;
  privateEquity: number;
  insurance: number;
  bank: number;
  otherFinancial: number;
}

/**
 * Net buying by investor type over `days` trading days `from`..`to`, in KRW. `institutions` splits
 * `institution` by kind; null when a day of the window has no split.
 */
export interface InvestorFlowWindow {
  days: number;
  from: string;
  to: string;
  individual: number;
  foreign: number;
  institution: number;
  tradedValue: number;
  institutions: InstitutionFlows | null;
}

/** Short selling over `days` trading days; `share` is the percent of the volume sold short. */
export interface ShortSaleWindow {
  days: number;
  from: string;
  to: string;
  volume: number;
  shortVolume: number;
  share: number | null;
}

/** Newest lending balance in shares (`value` in KRW) and its change over 5 and 20 trading days. */
export interface LendingBalance {
  date: string;
  balance: number;
  value: number | null;
  change5d: number | null;
  change20d: number | null;
}

/**
 * Newest margin loan balance (신용융자 잔고) in shares, `rate` its percent of the listed shares, and its
 * change over 5 and 20 trading days (Toss, a day late).
 */
export interface MarginBalance {
  date: string;
  balance: number;
  rate: number | null;
  change5d: number | null;
  change20d: number | null;
}

/**
 * Newest reported short position (공매도 순보유잔고: the positions at or past the reporting threshold) in
 * shares, KRW and percent of the listed shares, and its change in shares over 5 and 20 reported days
 * (KRX, two trading days late).
 */
export interface ShortPosition {
  date: string;
  balance: number;
  value: number | null;
  rate: number | null;
  change5d: number | null;
  change20d: number | null;
}

/** Foreign ownership of a domestic stock on one Seoul date, percent of listed shares. */
export interface ForeignRate {
  date: string;
  rate: number;
}

/**
 * Stored investor flows of a stock. `covered`: its market has a source (domestic stocks only);
 * windows are the complete 5- and 20-day ones, shortest first. `foreignRates`: the stored daily foreign
 * ownership of about the last 100 days, oldest first. `creditConfigured`: margin loans are collected
 * (Toss is set up). Shown only: the trading engine reads none of it.
 */
export interface StockFlows {
  symbol: string;
  configured: boolean;
  covered: boolean;
  tracked: boolean;
  creditConfigured: boolean;
  investors: InvestorFlowWindow[];
  shortSales: ShortSaleWindow[];
  lending: LendingBalance | null;
  margin: MarginBalance | null;
  shortPosition: ShortPosition | null;
  foreignRates: ForeignRate[];
}

/** One value per backtest horizon: 1, 2 and 3 months. */
export type PerHorizon<T> = [T, T, T];

/**
 * Forward returns of one grade per horizon, as fractions; null without observations. `mean`, `excess`
 * and `hit` pool every observation.
 */
export interface BacktestGrade {
  grade: StockGradeValue;
  count: PerHorizon<number>;
  mean: PerHorizon<number | null>;
  /** Mean return minus the same date's hold return. */
  excess: PerHorizon<number | null>;
  /** t-statistic of the grade's mean excess per rebalance date; null under 20 dates. */
  excessT: PerHorizon<number | null>;
  /** Share of observations beating the same date's hold return. */
  hit: PerHorizon<number | null>;
}

/**
 * The mean of one per-date measure over the `n` rebalance dates that have it, its Newey-West
 * t-statistic and the 95% block-bootstrap interval of the mean (`t`, `low`, `high`: null under 20 dates).
 */
export interface BacktestStat {
  mean: number | null;
  t: number | null;
  n: number;
  low: number | null;
  high: number | null;
}

/**
 * Walk-forward backtest of the account's grades on stored daily candles, momentum only.
 * Every 21 trading days each graded symbol is bought at the next close and held `horizons` trading
 * days; `hold` holds every graded symbol in equal weight. `grades` lists every grade, best first, and
 * `strong` the US symbols marked strong (a part of grade +2; zero counts without US symbols).
 * Per horizon, `ic` is the rank correlation of grade and forward return among the symbols of a date
 * (10 or more), `spread` the mean return of the best grade minus that of the worst, and `order` the
 * rank correlation of the grades with their excess returns. `verdict`: `ranked` when the IC is above
 * zero (t of 2 or more) at two of the three horizons, else `ends` when the spread is, else `none`;
 * `insufficient` when neither has a t-statistic.
 */
export interface GradeBacktest {
  from: string;
  to: string;
  symbols: number;
  rebalances: number;
  basis: GradeBasis | 'mixed' | '';
  factors: GradeFactorId[];
  horizons: PerHorizon<number>;
  hold: { count: PerHorizon<number>; mean: PerHorizon<number | null> };
  grades: BacktestGrade[];
  strong: BacktestGrade;
  ic: PerHorizon<BacktestStat>;
  spread: PerHorizon<BacktestStat>;
  order: PerHorizon<number | null>;
  verdict: 'ranked' | 'ends' | 'none' | 'insufficient';
}

/** Compared periods of the watchlist returns table, in display order. */
export type StockReturnPeriod = '1d' | '1w' | '1m' | '3m' | '6m' | '1y' | 'ytd';

/** One period's price return in the symbol's own currency: `change` is a ratio (0.012 = 1.2%) over the close of `from`. */
export interface StockPeriodReturn {
  from: string;
  change: number;
}

/**
 * One watchlist symbol's returns on its newest stored close (`date`, `close`; null without stored
 * candles). A period's base is the close on its target date or the trading day before; null when the
 * stored series starts after the target.
 */
export interface StockReturns {
  symbol: string;
  date: string | null;
  close: number | null;
  returns: Record<StockReturnPeriod, StockPeriodReturn | null>;
}

/** A correlation window: the months before the watchlist's newest stored close. */
export type CorrelationWindow = '3m' | '6m' | '1y';

/**
 * One watchlist symbol of the correlation matrix: the closes it was measured on (`yahoo` adjusted, or
 * `toss` when Yahoo lacks the window; null without closes in it) and its daily returns in the window.
 */
export interface CorrelationSymbol {
  symbol: string;
  prices: 'yahoo' | 'toss' | null;
  returns: number;
}

/**
 * The watchlist's daily log-return correlations over `window` (`from` to `to`, null without closes).
 * `matrix[i][j]` correlates `symbols[i]` and `symbols[j]` on the `counts[i][j]` returns between dates
 * both traded (null under `minReturns`). Over the `included` symbols, weighted equally:
 * `meanCorrelation` is the mean pairwise correlation, `effectiveCount` = n / (1 + (n − 1) × mean) the
 * number of uncorrelated symbols with the same variance, `effectiveBets` the exponential of the entropy
 * of the eigenvalue shares and `firstFactor` the largest share; null with fewer than two included.
 */
export interface StockCorrelation {
  window: CorrelationWindow;
  from: string | null;
  to: string | null;
  minReturns: number;
  symbols: CorrelationSymbol[];
  matrix: (number | null)[][];
  counts: number[][];
  included: string[];
  meanCorrelation: number | null;
  effectiveCount: number | null;
  effectiveBets: number | null;
  firstFactor: number | null;
}

/** Which way a thesis expects the price to go: `up` aims above the start price, `down` below it. */
export type ThesisDirection = 'up' | 'down';

/** `open` until a stored close decides it; `achieved` and `expired` are final, as is `canceled`. */
export type ThesisStatus = 'open' | 'achieved' | 'expired' | 'canceled';

/** A stored daily close on the price basis of a thesis' start price. */
export interface ThesisClose {
  date: string;
  close: number;
}

/**
 * One of the account's investment theses. The terms (direction, start price and date, target,
 * deadline) are fixed when written; only `note` changes. `resolvedDate`/`resolvedPrice` are the close
 * that decided an achieved or expired thesis (null for an expiry without a trading day in the window),
 * `latest` the newest stored close (null without candles). Times are RFC 3339.
 */
export interface StockThesis {
  id: number;
  symbol: string;
  name: string;
  currency: StockCurrency;
  direction: ThesisDirection;
  startPrice: number;
  startDate: string;
  startAt: string;
  targetPrice: number;
  deadline: string;
  note: string;
  createdAt: string;
  updatedAt: string;
  status: ThesisStatus;
  resolvedDate: string | null;
  resolvedPrice: number | null;
  canceledAt: string | null;
  latest: ThesisClose | null;
}

/** What a new thesis asks for; the server fixes the start price from its own quote. */
export interface NewStockThesis {
  symbol: string;
  direction: ThesisDirection;
  targetPrice: number;
  deadline: string;
  note: string;
}

/**
 * The sum of a set of judged (achieved or expired) theses. `hitRate` is achieved / judged. Returns are
 * ratios in each thesis' direction (a down thesis that fell 5% returned +0.05): `meanReturn` from the
 * start price to the deciding close over the `measured` ones (an expiry without a trading day has
 * none), `meanIndex` the compared index (KOSPI, KOSDAQ or S&P 500) over the same span and
 * `meanExcess` return minus index over the `indexed` ones, `beat` of which had a positive excess.
 * Means are null when nothing was measured.
 */
export interface ThesisScore {
  judged: number;
  achieved: number;
  hitRate: number | null;
  measured: number;
  meanReturn: number | null;
  indexed: number;
  meanIndex: number | null;
  meanExcess: number | null;
  beat: number;
}

/** Term groups of the scorecard: calendar days from the start date to the deadline. */
export type ThesisTerm = '1m' | '3m' | '6m' | '1y' | 'long';

/** One group of the scorecard: `key` is a direction, a term or a month (`YYYY-MM`). */
export interface ThesisScoreGroup<K extends string = string> extends ThesisScore {
  key: K;
}

/**
 * GET /api/stocks/theses/scorecard: the account's judged theses summed up in total, over the newest
 * ten decisions (`recent`), by direction, by term and by the month of the decision (the last six
 * months in Seoul, oldest first). `open` and `canceled` are only counted.
 */
export interface ThesisScorecard {
  total: ThesisScore;
  recent: ThesisScore;
  directions: ThesisScoreGroup<ThesisDirection>[];
  terms: ThesisScoreGroup<ThesisTerm>[];
  months: ThesisScoreGroup[];
  open: number;
  canceled: number;
}

/** Which side of the quote at writing a price alert's level was: `above` fires on a rise to it, `below` on a fall. */
export type PriceAlertDirection = 'above' | 'below';

/**
 * One price level the server watches during the market's regular session. `armed` is false after it
 * fired (`firedAt`, `firedPrice`) until the quote moves back past the level by the reset band.
 */
export interface PriceAlert {
  id: number;
  symbol: string;
  name: string;
  currency: StockCurrency;
  direction: PriceAlertDirection;
  price: number;
  createdAt: string;
  armed: boolean;
  firedAt: string | null;
  firedPrice: number | null;
}

/**
 * GET /api/stocks/alerts. `delivery`: the server sends alerts (Discord and Toss set up). `thesisNear`:
 * how near an open thesis' target (percent of the price) sends an alert, 0 for off.
 */
export interface StockAlerts {
  delivery: boolean;
  thesisNear: number;
  alerts: PriceAlert[];
}

/**
 * GET /api/stocks/morning-summary. `on`: the server sends the Discord morning summary on KRX trading
 * days at `time` (Seoul "HH:MM", null while off); `sentAt`: when the newest one went out (RFC 3339).
 */
export interface MorningSummaryStatus {
  on: boolean;
  time: string | null;
  sentAt: string | null;
}

/** One sleeve's week (or the account's, id ''): fractions over the day-end snapshots, null without them. */
export interface WeeklyBook {
  id: string;
  return: number | null;
  drawdown: number | null;
}

/** How many of the week's decisions had one reason. */
export interface WeeklyCount {
  reason: string;
  count: number;
}

/**
 * The trading part of a weekly review: `benchmark` is the S&P 500 held as it is over the same week,
 * `sp500` the account's S&P 500 exposure when the review was made (fractions). Counts have no won amount.
 */
export interface WeeklyTrading {
  running: boolean;
  mode: string;
  sleeves: WeeklyBook[];
  account: WeeklyBook;
  benchmark: number | null;
  sp500: number | null;
  orders: WeeklyCount[];
  held: WeeklyCount[];
  rejected: WeeklyCount[];
  halts: WeeklyCount[];
  /** Null without a paper book B, before both books closed a day, and in reviews made before there was one. */
  ab: WeeklyAB | null;
}

/** One paper book over the compared days (fractions but the yearly ratios, 0 in reviews made before they were kept; turnover a year). */
export interface WeeklyABBook {
  return: number;
  cagr: number;
  maxDrawdown: number;
  volatility: number;
  sharpe: number;
  sortino: number;
  calmar: number;
  turnover: number;
}

/**
 * Paper book A against book B up to the end of the week, over the `days` trading days both closed since
 * book B started. `enough`: `days` reaches `minDays`. returnGain, sharpeGain, drawdownRise and
 * drawdownLimit are the owner's bar (TradingBarVerdict), `pass` its verdict and `decision` what it says of
 * book B; `decision` is '' in reviews made under the earlier bar, whose `pass` is not this bar's.
 */
export interface WeeklyAB {
  from: string;
  to: string;
  days: number;
  minDays: number;
  enough: boolean;
  a: WeeklyABBook;
  b: WeeklyABBook;
  returnGain: number;
  sharpeGain: number;
  drawdownRise: number;
  drawdownLimit: number;
  pass: boolean;
  decision: 'adopt' | 'keep' | 'early' | '';
}

/** An expired thesis of the week: `close` is its deciding close on `date`, null when it had none. */
export interface WeeklyMiss {
  symbol: string;
  name: string;
  currency: 'KRW' | 'USD';
  direction: ThesisDirection;
  start: number;
  target: number;
  deadline: string;
  date: string | null;
  close: number | null;
}

/** The theses decided (and canceled) in the week, and the scorecard's total so far. */
export interface WeeklyTheses {
  achieved: number;
  missed: number;
  canceled: number;
  misses: WeeklyMiss[];
  judged: number;
  hitRate: number | null;
}

/** One item of next week: `time` in Seoul (HH:MM) or the earnings timing ('장 전', '장 후'), `symbol` for earnings. */
export interface WeeklyScheduleItem {
  date: string;
  time: string | null;
  market: 'KR' | 'US';
  title: string;
  symbol: string | null;
  estimated: boolean;
}

export interface WeeklySchedule {
  from: string;
  to: string;
  earnings: WeeklyScheduleItem[];
  indicators: WeeklyScheduleItem[];
  closures: WeeklyScheduleItem[];
  expiries: WeeklyScheduleItem[];
  /** The KOSPI 200 and MSCI reviews' closes and MSCI's announcements; [] in a review made before they were listed. */
  rebalances: WeeklyScheduleItem[];
  /** The auto-trading ETFs' projected distribution ex-dates; [] in a review made before they were listed. */
  distributions: WeeklyScheduleItem[];
}

export type WeeklyAIStatus = 'ok' | 'off' | 'over_budget' | 'failed' | 'rejected' | 'pending';

/** What DeepSeek added to a review: the sentences kept, and the call's cost in won. */
export interface WeeklyAI {
  status: WeeklyAIStatus;
  model: string | null;
  lines: string[];
  costKrw: number;
}

/**
 * One weekly review, Monday `week` to Sunday `to`: `trading` is null when the ledger was not read,
 * `late` when it was made after its Sunday's time (the server was off), `sentAt` when Discord got it.
 */
export interface WeeklyReview {
  week: string;
  to: string;
  trading: WeeklyTrading | null;
  theses: WeeklyTheses;
  schedule: WeeklySchedule;
  createdAt: string;
  late: boolean;
  sentAt: string | null;
  ai: WeeklyAI;
}

/**
 * GET /api/stocks/weekly-reviews: whether this server makes reviews (Sundays at `time`, Seoul), posts them
 * to Discord and adds AI sentences, the month's AI budget and cost in won, and the newest reviews first.
 */
export interface WeeklyReviews {
  on: boolean;
  time: string | null;
  discord: boolean;
  ai: boolean;
  budgetKrw: number;
  monthCostKrw: number;
  items: WeeklyReview[];
}
