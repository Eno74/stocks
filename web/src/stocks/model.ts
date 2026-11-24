// Data model of the stocks screen (DASHBOARD_STOCKS_EMAIL and DASHBOARD_STOCKS_MEMBERS accounts only).
// Spec: docs/data-model.md. Timestamps are RFC 3339 strings unless noted.

/** Currency used for a stock's prices, amounts and fees. */
export type StockCurrency = 'KRW' | 'USD';

/** Aggregation interval of stock chart candles. */
export type StockInterval = 'day' | 'week' | 'month';

/** Source of an account or trade. Only the manual ledger exists: no brokerage account is linked or read. */
export type StockBroker = 'manual';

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

/** OHLCV candle dated by the market's local trading day. */
export interface StockCandle {
  date: string;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
}

/** Listed stock matching a symbol or company-name search. */
export interface StockSearchResult {
  symbol: string;
  name: string;
  market: string;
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

/** Account position with nullable valuation and percentage return. */
export interface StockHolding {
  symbol: string;
  name: string;
  currency: StockCurrency;
  quantity: number;
  averagePrice: number;
  price: number | null;
  marketValue: number | null;
  profitLoss: number | null;
  profitRate: number | null;
}

/** Manually maintained account with its holdings valued at current quotes. */
export interface PortfolioAccount {
  id: string;
  broker: StockBroker;
  name: string;
  holdings: StockHolding[];
}

/** The session account's manual accounts and the current USD-to-KRW rate. */
export interface Portfolio {
  usdKrw: number | null;
  accounts: PortfolioAccount[];
}

/** Manually entered trade. */
export interface StockTrade {
  id: string;
  accountId: string;
  broker: StockBroker;
  date: string;
  symbol: string;
  name: string;
  side: 'buy' | 'sell';
  quantity: number;
  price: number | null;
  amount: number | null;
  fee: number | null;
  currency: StockCurrency;
}

/** The session account's trade history. */
export interface StockTradeList {
  trades: StockTrade[];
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

/** Events of the stocks owner's watchlist and holdings, by date, and the state of every source. */
export interface StockEventList {
  events: StockEvent[];
  sources: StockEventSource[];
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

/** Seven-step grade: +3 very favorable to -3 very unfavorable. */
export type StockGradeValue = -3 | -2 | -1 | 0 | 1 | 2 | 3;

/** Grade factors in display order; equal weights. */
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
 * One factor of a grade. `ok` has a percentile (1 = most favorable) and its basis; `accumulating`:
 * still building up, `remaining` more days to the next requirement, which `waitFor` names (`history`:
 * own past values to rank against, trading days; `input`: the input history the value needs, calendar
 * days of consensus for revision, trading days otherwise); `no-data`: this symbol lacks it that day;
 * `no-source`: the server has no feed for it (revision and flow of US stocks; grades of the previous
 * model also say so for quality and domestic flows).
 */
export interface GradeFactor {
  id: GradeFactorId;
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
 * Newest grade of one symbol. `score` (0..1, 1 best) is the rank of the factor mean;
 * `rank` (1 best) and `count` are among the peers, or `count` own past days for basis `history`.
 * `nextUp` is the score that reaches the next grade, `fallBelow` the score under which this one
 * drops (null at the ends). `direction` compares with `monthAgo`, the grade 30 days earlier.
 * `preview`: computed on request for a symbol the account does not track, against its tracked ones
 * (counted in `count` with it): newest day only, no hysteresis (`fallBelow` is the band's lower bound),
 * no `monthAgo` and no history.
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

/** Net buying by investor type over `days` trading days `from`..`to`, in KRW. */
export interface InvestorFlowWindow {
  days: number;
  from: string;
  to: string;
  individual: number;
  foreign: number;
  institution: number;
  tradedValue: number;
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
 * Stored investor flows of a stock. `covered`: its market has a source (domestic stocks only);
 * windows are the complete 5- and 20-day ones, shortest first.
 */
export interface StockFlows {
  symbol: string;
  configured: boolean;
  covered: boolean;
  tracked: boolean;
  investors: InvestorFlowWindow[];
  shortSales: ShortSaleWindow[];
  lending: LendingBalance | null;
}

/** One value per backtest horizon: 1, 2 and 3 months. */
export type PerHorizon<T> = [T, T, T];

/** Forward returns of one grade per horizon, as fractions; null without observations. */
export interface BacktestGrade {
  grade: StockGradeValue;
  count: PerHorizon<number>;
  mean: PerHorizon<number | null>;
  /** Mean return minus the same date's hold return. */
  excess: PerHorizon<number | null>;
  /** Share of observations beating the same date's hold return. */
  hit: PerHorizon<number | null>;
}

/**
 * One grade scale: seven steps, or five (±3 merged into ±2), best grade first. `ordered`: the excess
 * return falls strictly from the best to the worst grade with 20+ observations; null under three such
 * grades. `spread` is the best such grade's excess minus the worst's.
 */
export interface BacktestScale {
  steps: 7 | 5;
  grades: BacktestGrade[];
  ordered: PerHorizon<boolean | null>;
  spread: PerHorizon<number | null>;
}

/**
 * Walk-forward backtest of the account's grades on stored daily candles, momentum and chart only.
 * Every 21 trading days each graded symbol is bought at the next close and held `horizons` trading
 * days; `hold` holds every graded symbol in equal weight.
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
  scales: [BacktestScale, BacktestScale];
  recommended: 'seven' | 'five' | 'none' | 'insufficient';
}

/** Manually maintained brokerage account owned by the signed-in user. */
export interface ManualAccount {
  id: number;
  name: string;
}

/** Complete input for creating or replacing a manually entered trade. */
export interface ManualTradeInput {
  accountId: number;
  date: string;
  symbol: string;
  side: 'buy' | 'sell';
  quantity: number;
  price: number;
  fee: number;
}

/** Stored manual trade with its server-issued ID. */
export interface ManualTrade extends ManualTradeInput {
  id: number;
}

/**
 * 'stopLoss': loss % from the average price; 'weightCap': max % of the priced holdings; 'earningsBlackout':
 * no new buys this many days before an earnings date; 'cashFloor': min cash % of holdings plus cash.
 */
export type StockRuleKind = 'stopLoss' | 'weightCap' | 'earningsBlackout' | 'cashFloor';

/** Complete input for creating or replacing a rule (POST/PATCH /api/stocks/rules). */
export interface StockRuleInput {
  kind: StockRuleKind;
  /** Null covers every holding (every tracked symbol for earningsBlackout); a symbol's own rule replaces it. Always null for cashFloor. */
  symbol: string | null;
  value: number;
  /** Won cash weighed by cashFloor; null for every other kind. */
  cash: number | null;
}

/** Stored rule with its server-issued ID. */
export interface StockRule extends StockRuleInput {
  id: number;
}
