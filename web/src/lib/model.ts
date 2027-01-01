// Types shared by the whole page. The stocks types live in stocks/model.ts.

/** The signed-in account (GET /api/auth/me). */
export interface Account {
  id: number;
  email: string;
}

/** One daily won-dollar closing rate (GET /api/economy/usdkrw). */
export interface RatePoint {
  /** YYYY-MM-DD */
  date: string;
  value: number;
}

// ---- Auto-trading (/api/trading/*, docs/trading.md). Amounts are won unless a field says otherwise;
// times are RFC 3339 strings.

export type TradingMode = 'off' | 'paper' | 'mock' | 'live';
/** active: orders flow; reducing: no new buys, sells and cancels only; halted: no orders. */
export type TradingHalt = 'active' | 'reducing' | 'halted';
export type TradingActor = 'web' | 'discord' | 'auto';

/** The saved trading state. `reason` is the owner's words, or the trigger of an automatic change. */
export interface TradingState {
  mode: TradingMode;
  halt: TradingHalt;
  reason: string;
  /** Null before the engine first saved a state. */
  changedAt: string | null;
  /** '' before the engine first saved a state. */
  changedBy: TradingActor | '';
}

/** The money of a sleeve or the whole account. */
export interface TradingBook {
  /** Null when the capital limit is unset. */
  capital: number | null;
  /**
   * The capital and the realized profit (distributions included) less the cost of the holdings; null
   * without a capital. The sweep sleeve's can be below 0: it spends the other sleeves' leftovers.
   */
  cash: number | null;
  /** Cost of the holdings plus the unfilled part of open buys. */
  invested: number;
  /** Market value, unrealized profit, today's profit and the loss from the peak (positive): null
   * while a holding has no quote. */
  value: number | null;
  /** Sells against their average cost, plus the distributions booked (`dividends`). */
  realized: number;
  /** The distributions booked to the holdings, net of the tax withheld; part of `realized`. */
  dividends: number;
  unrealized: number | null;
  dayPnl: number | null;
  drawdown: number | null;
  /** Orders that passed the risk check this trading day. */
  ordersToday: number;
}

export interface TradingHolding {
  symbol: string;
  currency: 'KRW' | 'USD';
  quantity: number;
  /** In the symbol's currency. */
  avgPrice: number;
  /** Won. */
  cost: number;
  /** The engine's latest trade price in the symbol's currency; null without a quote. */
  price: number | null;
  value: number | null;
  unrealized: number | null;
  /** The ETF's fund type (internal/trading config.go fundTypes); '' for a single stock or an ETF not listed there. */
  fund: TradingFund;
  /** The latest premium read of a KRX ETF the engine watches; null before one, for a stock, or without KIS. */
  premium: TradingPremium | null;
}

/**
 * One stock of the owner's real Toss account (GET /api/trading/account, internal/trading account.go) as
 * Toss values it, every amount and price in its currency; `quantity` may be a fraction. Rates are
 * fractions (0.1 is 10%); `pnl` is before selling costs.
 */
export interface TradingAccountPosition {
  symbol: string;
  name: string;
  market: 'KR' | 'US';
  currency: 'KRW' | 'USD';
  quantity: number;
  avgPrice: number;
  price: number;
  cost: number;
  value: number;
  pnl: number;
  pnlRate: number;
  dayPnl: number;
  dayRate: number;
}

/** An amount of the real account in each currency: won of the KRX stocks, dollars of the US ones. */
export interface TradingMoney {
  krw: number;
  usd: number;
}

/**
 * The owner's real Toss account, read from Toss when asked, apart from the auto-trading ledger. `usdkrw`
 * is Toss's USD/KRW middle rate, null when it holds no dollar stock or that read failed. `pnlRate` and
 * `dayRate` are Toss's, of the whole account in won at the current rate.
 */
export interface TradingAccount {
  at: string;
  usdkrw: number | null;
  positions: TradingAccountPosition[];
  cost: TradingMoney;
  value: TradingMoney;
  pnl: TradingMoney;
  dayPnl: TradingMoney;
  pnlRate: number;
  dayRate: number;
}

/**
 * A KRX ETF's market price against its NAV per share (internal/trading premium.go), recorded and shown
 * only: no check reads it. `state` 'none' is a read that failed, with only `limit` and `overseas`.
 * `navKind` 'inav' is the exchange's intraday estimate, 'nav' the latest NAV read outside the session.
 * `premium`, `trackingError` and `limit` (the alert limit, 0 off) are percentages.
 */
export interface TradingPremium {
  state: 'ok' | 'none';
  at?: string;
  navKind?: 'inav' | 'nav';
  price?: number;
  nav?: number;
  premium?: number;
  prevNav?: number;
  trackingError?: number;
  limit: number;
  overseas?: boolean;
}

/** How the account tax comparison (stocks/accountTax.ts) taxes a fund's trading gain. */
export type TradingFund = 'domestic_equity' | 'foreign_equity' | 'bond' | 'commodity' | '';

export interface TradingSleeve extends TradingBook {
  id: string;
  /** The strategy's name; '' for a sleeve kept in cash. */
  strategy: string;
  /** Share of the capital; null for a sleeve no longer configured that still has fills. */
  weight: number | null;
  holdings: TradingHolding[];
}

export type TradingIntentState =
  | 'submitting'
  | 'accepted'
  | 'partially_filled'
  | 'filled'
  | 'canceled'
  | 'rejected'
  | 'unknown'
  | 'stuck';

export type TradingEventKind =
  | 'sent'
  | 'accepted'
  | 'partially_filled'
  | 'filled'
  | 'rejected'
  | 'canceled'
  | 'unknown'
  | 'stuck'
  | 'reconciled';

/** One thing that happened to an order. Fills are cumulative; fx is won per unit of the currency. */
export interface TradingOrderEvent {
  id: number;
  at: string;
  kind: TradingEventKind;
  filledQuantity: number | null;
  avgPrice: number | null;
  fx: number | null;
  brokerOrderId: string | null;
  errorCode: string | null;
}

/** One check of the risk check: the value measured, its limit (null: unset, which fails) and the outcome. */
export interface TradingRiskCheck {
  check: string;
  value: number;
  limit: number | null;
  ok: boolean;
}

export interface TradingRiskResult {
  outcome: 'pass' | 'reject' | 'wait';
  quantity: number;
  escalate?: TradingHalt;
  trigger?: string;
  checks: TradingRiskCheck[];
}

/**
 * The quote book an order that passed the risk check was decided on (docs/trading.md 7 '주문 전 호가 확인').
 * Prices are in the order's currency; `spreadBp`, `tick`, `ticks` and `depthRatio` are absent unless `state` is
 * 'ok'. `outcome` 'reject' is a buy held until its order window's last check and skipped for the day.
 */
export interface TradingBookCheck {
  state: 'ok' | 'none' | 'invalid' | 'stale';
  at?: string;
  bid?: number;
  ask?: number;
  bidVolume?: number;
  askVolume?: number;
  spreadBp?: number;
  tick?: number;
  ticks?: number;
  depthRatio?: number;
  outcome: 'pass' | 'reject' | 'wait';
  checks?: TradingRiskCheck[];
  /** The wait of a buy held before: since when, for how many checks, and the book at the first hold. */
  held?: { since: string; checks: number; bid: number; ask: number; spreadBp: number; lastPrice: number };
}

/** The risk check of an order, against its sleeve and against the account, and its quote book. */
export interface TradingRiskVerdict {
  outcome: 'pass' | 'reject' | 'wait';
  quantity: number;
  escalate?: TradingHalt;
  trigger?: string;
  sleeve: TradingRiskResult;
  account: TradingRiskResult;
  book?: TradingBookCheck;
  /** The premium read right before a KRX ETF order was sent; it decides nothing. */
  premium?: TradingPremium;
  /** A sale the owner made in the broker's app, no order of the bot's: the broker's order and what all of it sold. */
  hand?: { orderId: string; filled: number };
}

/**
 * One order intent of a sleeve. `events` is in the logs (GET /api/trading/intents and
 * /api/trading/log) only, `signal` in GET /api/trading/log only; each is absent when the intent has none.
 */
export interface TradingIntent {
  id: number;
  clientOrderId: string;
  sleeve: string;
  signalId: number | null;
  broker: 'paper' | 'kis-mock' | 'toss';
  mode: TradingMode;
  symbol: string;
  market: 'KR' | 'US';
  currency: 'KRW' | 'USD';
  side: 'buy' | 'sell';
  orderType: 'limit' | 'market';
  quantity: number;
  /** In the order's currency; null for a market order. */
  limitPrice: number | null;
  expectedAmount: number;
  filledQuantity: number;
  riskPassed: boolean;
  risk: TradingRiskVerdict | null;
  state: TradingIntentState;
  brokerOrderId: string | null;
  createdAt: string;
  updatedAt: string;
  events?: TradingOrderEvent[];
  signal?: TradingSignal;
}

/** GET /api/trading/status */
export interface TradingStatus extends TradingState {
  /**
   * The mode this server started in ('off' without an engine): the cap of the saved mode. A server
   * started in 'live' places no order before the saved mode is 'live' too (POST /api/trading/live).
   */
  engineMode: TradingMode;
  /** The engine runs in this server. */
  running: boolean;
  /** Its broker matched the ledger since the start: a resume needs it. */
  reconciled: boolean;
  /** YYYY-MM-DD, Seoul 07:00 to 07:00. */
  tradingDay: string;
  /** When the engine last read quotes; null before. */
  quotesAt: string | null;
  usdKrw: number | null;
  account: TradingBook;
  sleeves: TradingSleeve[];
  /** The newest 20 intents, newest first. */
  recentIntents: TradingIntent[];
  /**
   * The orders whose outcome is not known, oldest first: each blocks its symbol until the owner writes
   * down what became of it (POST /api/trading/release).
   */
  stuckIntents: TradingIntent[];
  /** on: alerts go to the Discord trading channel; haltFailures: halt alerts that failed in a row. */
  alerts: { on: boolean; haltFailures: number };
  /** The account's S&P 500 exposure, shown only: no risk check reads it. */
  sp500: TradingExposure;
  /** What the engine's latest check decided for each sleeve; null before one (or without the engine). */
  outlook: TradingOutlook | null;
  /** The same of book B; null without one. */
  trialOutlook: TradingOutlook | null;
}

/**
 * What one book's latest check decided (internal/trading/outlook.go): each strategy sleeve in the
 * configuration's order, under the halt state it decided with.
 */
export interface TradingOutlook {
  at: string;
  halt: TradingHalt;
  sleeves: TradingSleeveOutlook[];
}

export interface TradingSleeveOutlook {
  id: string;
  strategy: string;
  /** Why the strategy holds still, in whole or in part, as the engine logs it (English); '' when it does not. */
  rest: string;
  /** An input it needs was missing this check. */
  partial: boolean;
  /** It did not decide: the sweep sleeve waits while another sleeve's decision is partial. */
  waits: boolean;
  /** Won its whole shares leave unbought (a share costs more than the room left). */
  leftover: number;
  /** When its rule next wants more without new data (the next installment, the next month's signal). */
  due: string | null;
  orders: TradingPendingOrder[];
}

/**
 * An order a target asks for that did not go out: `skip` is why ('window' while its market is closed,
 * 'halt', 'stopped', 'busy', 'rejected', …; '' when the risk check decided: `outcome`), `at` when it
 * may go next (null when nothing tells). `side` is '' when the check does not hold the order.
 */
export interface TradingPendingOrder {
  symbol: string;
  market: string;
  side: 'buy' | 'sell' | '';
  shares: number;
  skip: string;
  outcome: '' | 'pass' | 'reject' | 'wait';
  at: string | null;
}

/**
 * The market value of the listings of one index family the account holds, over its equity (capital
 * plus realized and unrealized profit). Values are null while a listing has no quote; weights also
 * without a capital.
 */
export interface TradingExposure {
  weight: number | null;
  value: number | null;
  /** Each listing held, by symbol: `index` is the S&P 500 or one mostly inside it (NASDAQ-100). */
  parts: { symbol: string; index: string; value: number | null; weight: number | null }[];
}

/** The answer of POST /api/trading/halt, POST /api/trading/resume and POST /api/trading/live. */
export interface TradingHaltResult {
  changed: boolean;
  state: TradingState;
}

/**
 * What the owner read in the broker's app about a stuck order. Nothing filled: only `filledQuantity` 0.
 * `avgPrice` is in the order's currency, `fx` the won per dollar to book a dollar fill at (a dollar order's only).
 */
export interface TradingRelease {
  filledQuantity: number;
  avgPrice?: number;
  fx?: number;
  /** The broker's ids of orders the owner says to have placed in the app, not looked at for the stuck one. */
  ownOrders?: string[];
}

/** An ended order at the broker; `at` is when it filled, or was ordered. */
export interface TradingBrokerOrder {
  id: string;
  at: string | null;
  quantity: number;
  filledQuantity: number;
  avgPrice: number;
}

/**
 * GET /api/trading/release?intentId=: an order of a stuck one's symbol and side. `maybe`: it may be the stuck one, or
 * be the owner's own; otherwise `why`: its share count or a price the limit rules out, or 'bot', the stuck one itself
 * before the owner changed it in the app.
 */
export interface TradingReleaseOrder extends TradingBrokerOrder {
  maybe: boolean;
  why: '' | 'quantity' | 'price' | 'bot';
}

/** What a sale takes from one sleeve, or a sleeve holds. */
export interface TradingHandPart {
  sleeve: string;
  quantity: number;
}

/**
 * GET /api/trading/hand-sales: a symbol the broker holds fewer shares of than the ledger. `orders` are the sales the
 * ledger does not know, each with what booking it now takes from the `sleeves`; `unexplained` is what is short even
 * with all of them booked. `blocked` is why none can be booked now, in words, '' when one can.
 */
export interface TradingHandSymbol {
  symbol: string;
  market: 'KR' | 'US';
  currency: 'KRW' | 'USD';
  ledger: number;
  broker: number;
  short: number;
  unexplained: number;
  sleeves: TradingHandPart[];
  orders: (TradingBrokerOrder & { sleeves: TradingHandPart[] })[];
  blocked: string;
}

/** GET /api/trading/intents?date= */
export interface TradingIntentLog {
  date: string;
  intents: TradingIntent[];
}

export interface TradingSignal {
  id: number;
  sleeve: string;
  strategy: string;
  version: number;
  mode: TradingMode;
  asOf: string;
  symbol: string;
  targetKind: 'quantity' | 'weight';
  target: number;
  /** The indicator values the strategy used. */
  evidence: Record<string, number> | null;
  createdAt: string;
  /** What the engine saw around the order it made of the target; null for a signal written before notes were kept. */
  note: TradingSignalNote | null;
}

/**
 * What the engine saw around an order (docs/trading.md 8 '화면 API'): the strategy's English reason to hold still in whole
 * or part that check (`rest`, a veto of other picks, the credit rule), the sleeve's shares held, those the target asked
 * (`want`) and those after the adjustment of new buys (`shares`), the order's shares before the risk check (`order`, cut
 * to the order amount limit), the adjustment (`multiplier`, `source`) when it cut the new buys, and for an order that takes
 * the place of ones that day left unfilled how many they are (`reprice`) and the first one's limit price (`first`).
 */
export interface TradingSignalNote {
  rest?: string;
  held: number;
  want: number;
  shares: number;
  order: number;
  multiplier?: number;
  source?: string;
  reprice?: number;
  first?: number;
}

/** The reviewer's verdict on a candidate of the stocks sleeve (docs/trading.md 9 '평가 거부권'). */
export interface TradingReview {
  symbol: string;
  verdict: 'pass' | 'hold';
  reason: string;
  at: string;
}

export type TradingBookId = 'A' | 'B';

/**
 * One order of a symbol with a share filled, of paper book A or B: `date` is the market-local date of its last fill (the
 * daily bar it falls in), `quantity` the shares filled and `price` their average in the order's currency. `intent` carries
 * its signal; `review` is the reviewer's latest verdict on the symbol before a buy of the stocks sleeve, else null.
 */
export interface TradingFill {
  book: TradingBookId;
  date: string;
  at: string;
  quantity: number;
  price: number;
  intent: TradingIntent;
  review: TradingReview | null;
}

/** GET /api/trading/fills?symbol=: books A and B, the latest fill first. */
export interface TradingFills {
  symbol: string;
  fills: TradingFill[];
}

/** GET /api/trading/signals?date= */
export interface TradingSignalLog {
  date: string;
  signals: TradingSignal[];
}

export interface TradingDailyPnl {
  date: string;
  sleeve: string;
  realized: number;
  unrealized: number;
  fees: number;
  taxes: number;
  capital: number;
}

/** GET /api/trading/pnl?from=&to= */
export interface TradingPnl {
  from: string;
  to: string;
  rows: TradingDailyPnl[];
}

export interface TradingAuditEntry {
  id: number;
  at: string;
  actor: TradingActor;
  action: 'mode' | 'limit' | 'halt' | 'reduce' | 'resume' | 'release';
  /**
   * mode/halt/reduce/resume: { from, to } states and, on a live web resume, throughEvent (last order event id);
   * limit: { sleeve?, key, from, to }; release: { intent, sleeve, symbol, side,
   * currency, quantity, filled, avgPrice?, fx?, brokerOrderId?, ownOrders?, reason }, or of a sale the owner made in the
   * app { handSale: true, symbol, currency, brokerOrderId, soldAt, filled, avgPrice, fx, sleeves, reason }, or
   * of a doubt whether a symbol split that the bot ended { by: 'bot', notSplit: true, doubt, symbol, currency, knownDay, known, price,
   * reason, evidence } (actor auto).
   */
  detail: unknown;
}

/** GET /api/trading/audit?limit= */
export interface TradingAudit {
  entries: TradingAuditEntry[];
}

/**
 * A distribution the ledger booked to a sleeve (internal/trading dividends.go): `shares` held before
 * the ex-date, `amount` per share in `currency`, `rate` the tax withheld, `fx` the won per unit it was
 * booked at; `gross`, `tax` and `net` are won, `net` counted on `payDate` (estimated).
 */
export interface TradingDividend {
  id: number;
  /** When the server booked it. */
  at: string;
  sleeve: string;
  symbol: string;
  currency: 'KRW' | 'USD';
  exDate: string;
  payDate: string;
  shares: number;
  amount: number;
  rate: number;
  fx: number;
  gross: number;
  tax: number;
  net: number;
}

/**
 * GET /api/trading/log?from=&to=: the trading days from..to (inclusive, at most 92), the engine's
 * broker's intents with their signals and events, the audit rows and the distributions booked; all
 * newest first.
 */
export interface TradingLog {
  from: string;
  to: string;
  intents: TradingIntent[];
  audit: TradingAuditEntry[];
  dividends: TradingDividend[];
}

/** One point of an equity curve: the capital at the start, a trading day's end, or the latest quotes. */
export interface TradingCurvePoint {
  date: string;
  kind: 'start' | 'close' | 'now';
  /** Won. */
  equity: number;
}

/** The account's (no id) or one sleeve's equity since the start. */
export interface TradingCurve {
  id?: string;
  capital: number;
  points: TradingCurvePoint[];
}

/** The account's capital in `symbol` at the last close before the start (baseDate), held. */
export interface TradingBenchmark {
  symbol: string;
  baseDate: string;
  baseClose: number;
  /** At the account's points. */
  points: TradingCurvePoint[];
}

/**
 * One paper book over the compared days, as fractions but the ratios: the return, that return a year,
 * the deepest fall from a high, the yearly volatility, the yearly Sharpe, Sortino and Calmar ratios and
 * half the won traded over the mean equity, a year.
 */
export interface TradingBookRecord {
  book: 'A' | 'B';
  /** The book's halt state now. */
  halt: TradingHalt;
  return: number;
  cagr: number;
  maxDrawdown: number;
  volatility: number;
  sharpe: number;
  sortino: number;
  calmar: number;
  turnover: number;
  orders: number;
}

/**
 * The owner's bar (docs/trading.md 11 '해석할 때'): a trial passes with a higher yearly return, a higher
 * Sharpe ratio and a maximum drawdown at most `drawdownRise` (a fraction) deeper than its base's;
 * `minDays` is how many trading days the paper books' comparison needs before it decides.
 */
export interface TradingBar {
  minDays: number;
  drawdownRise: number;
}

/**
 * The bar applied to a trial against its base: how much higher its yearly return, its Sharpe ratio and
 * how much deeper its maximum drawdown (fractions but the ratio), the deepening allowed, and the verdict.
 */
export interface TradingBarVerdict {
  returnGain: number;
  sharpeGain: number;
  drawdownRise: number;
  drawdownLimit: number;
  pass: boolean;
}

/**
 * The two books' equity at the close of `date`, each over its own equity just before the comparison's
 * first day, and the held benchmark's over its last close before it (null without its closes).
 */
export interface TradingBooksPoint {
  date: string;
  a: number;
  b: number;
  held: number | null;
}

/**
 * The benchmark over the compared days: `symbol` bought whole just before them and held, its
 * distributions reinvested after their tax. `versusA` and `versusB` are the bar applied to each book
 * against it, shown only.
 */
export interface TradingHeldRecord {
  symbol: string;
  return: number;
  cagr: number;
  maxDrawdown: number;
  volatility: number;
  sharpe: number;
  sortino: number;
  calmar: number;
  versusA: TradingBarVerdict;
  versusB: TradingBarVerdict;
}

/** One sleeve of a book's plan; the fields a strategy does not have are empty or 0. */
export interface TradingSleevePlan {
  id: string;
  strategy: string;
  weight: number;
  symbols: string[];
  /** The symbol a momentum sleeve rests in. */
  cash: string;
  /** How many a momentum sleeve picks. */
  top: number;
  /** What a momentum pick must beat: the cash symbol's return, its moving average, or both. */
  filter: '' | 'cash' | 'ma' | 'both';
  maMonths: number;
  /** How many months an accumulating sleeve spreads its capital over. */
  installments: number;
}

/**
 * What paper book B runs: its round and the trading day it started (null before its first check),
 * whether the round it is configured for waits for the next KRX order window, whether it reinvests what
 * it earns, and its loss limits as fractions.
 */
export interface TradingBookPlan {
  round: number;
  start: string | null;
  waiting: boolean;
  compound: boolean;
  drawdown: number;
  dailyLoss: number;
  sleeves: TradingSleevePlan[];
}

/** What the bar says of book B: adopt it (shown only), keep book A's rules, or too early before the minimum days. */
export type TradingDecision = 'adopt' | 'keep' | 'early';

/**
 * Paper book A (the rules in use) against book B (the trial) over the `days` trading days both closed
 * since book B started. `enough` is whether `days` reaches `minDays`; before that the verdict is a
 * reading only and the decision early. `trial` names book B's adjuster ("" for none).
 */
export interface TradingComparison {
  from: string;
  to: string;
  days: number;
  minDays: number;
  enough: boolean;
  trial: string;
  a: TradingBookRecord;
  b: TradingBookRecord;
  /** Null without the benchmark's closes. */
  held: TradingHeldRecord | null;
  verdict: TradingBarVerdict;
  decision: TradingDecision;
  /** One point per compared day, oldest first. */
  curve: TradingBooksPoint[];
}

/** GET /api/trading/performance */
export interface TradingPerformance {
  /** The trading day the ledger started; null before. */
  start: string | null;
  /** Null before the start or without a capital. */
  account: TradingCurve | null;
  sleeves: TradingCurve[];
  /** Null without an accumulating sleeve, its closes, or a close before the start. */
  benchmark: TradingBenchmark | null;
  /** Null without a book B, or before both books closed a day since it started. */
  comparison: TradingComparison | null;
  /** What book B runs; null without one. */
  trial: TradingBookPlan | null;
  /** The bar the account is also held against the benchmark by. */
  bar: TradingBar;
}

export interface TradingLimitKey {
  key: string;
  /** Which way a value tightens the limit. */
  tighter: 'lower' | 'higher';
  /** STOCKS_TRADING_MAX_* value; null without one. */
  cap: number | null;
  default: number | null;
  /** The account's saved row; null without one. */
  saved: number | null;
  /** In force; null when unset (every order needing it is refused). */
  value: number | null;
}

export interface TradingSleeveLimits {
  id: string;
  weight: number;
  saved: Record<string, number>;
  values: Record<string, number>;
}

/** GET and PUT /api/trading/limits. PUT takes { sleeve?, key, value } and only tightens. */
export interface TradingLimits {
  keys: TradingLimitKey[];
  sleeves: TradingSleeveLimits[];
}

/** Why the rule did not pick a stock of the pool (docs/trading.md 9 '종목 자동 선정'); '' for a pick. */
export type TradingPoolWhy = '' | 'size' | 'price' | 'turnover' | 'grade' | 'filing' | 'fund' | 'no grade' | 'no bars' | 'fx';

/** How the rule judged one stock in a week; the won amounts are 0 when unknown. */
export interface TradingPoolPick {
  symbol: string;
  market: 'KR' | 'US';
  rank: number;
  grade: number;
  score: number;
  priceKrw: number;
  turnoverKrw: number;
  picked: boolean;
  why?: TradingPoolWhy;
}

/** The outside reviewer's verdict on a candidate of a week. */
export interface TradingUniverseReview {
  symbol: string;
  verdict: 'pass' | 'hold';
  reason: string;
  at: string;
}

/** One week's pick: made at createdAt, reviewed until reviewDue (null: none asked), in effect from closedAt. */
export interface TradingUniverseWeek {
  week: string;
  createdAt: string;
  reviewDue: string | null;
  closedAt: string | null;
  picks: TradingPoolPick[];
  reviews: Record<string, TradingUniverseReview>;
}

/** The owner's standing override of a stock: always a candidate or never one. */
export interface TradingUniverseOverride {
  symbol: string;
  action: 'include' | 'exclude';
  reason: string;
  changedAt: string;
}

/** One change of the overrides' audit ('clear' dropped one). */
export interface TradingUniverseChange {
  at: string;
  symbol: string;
  action: 'include' | 'exclude' | 'clear';
  reason: string;
}

/**
 * GET /api/trading/universe: the rule (a share at most maxPrice won, at least minTurnover won traded a
 * session, the grade floor, no adverse filing within vetoDays; the first size picked), the newest week
 * and the one in effect, and the overrides. PUT /api/trading/universe/overrides takes
 * { symbol, action: 'include' | 'exclude' | 'clear', reason } and answers the same.
 */
export interface TradingUniverse {
  rule: { size: number; minTurnover: number; maxPrice: number; review?: boolean };
  minGrade: number;
  vetoDays: number;
  reviewer: boolean;
  latest: TradingUniverseWeek | null;
  effective: TradingUniverseWeek | null;
  overrides: TradingUniverseOverride[];
  changes: TradingUniverseChange[];
}
