// Stocks requests (/api/stocks/...) on the shared request helpers of lib/api.ts. Errors carry only a
// fixed description; the response body is never read into an error or a log.
import { BAD_SHAPE, JSON_BODY_HEADERS, JSON_HEADERS, readJson, request, ServerError } from '../lib/api.ts';
import { isNum, isNumOrNull, isRecord, isStringArray, isStrOrNull } from '../lib/guards.ts';
import type {
  BacktestStat,
  BrokerConsensus,
  ConsensusChange,
  ConsensusSnapshot,
  CorrelationSymbol,
  CorrelationWindow,
  DigestFiling,
  EarningsReaction,
  EarningsSurprise,
  EtfPremium,
  EtfPremiumAnswer,
  ForeignRate,
  FundamentalField,
  FundamentalReason,
  FundamentalsSnapshot,
  GradeBacktest,
  GradeBasis,
  GradeFactor,
  GradeFactorId,
  GradeMetric,
  GradePoint,
  IndexClose,
  InsiderSummary,
  InstitutionFlows,
  InstitutionHolding,
  InstitutionManager,
  InstitutionQuarter,
  InvestorFlowWindow,
  LendingBalance,
  LiveStatus,
  LiveTick,
  MarginBalance,
  MarketCalendar,
  MarketCalendarEvent,
  MarketCalendarMarket,
  MarketFlowId,
  MarketFlows,
  MarketFlowSeries,
  MarketFlowSource,
  MarketFlowSourceId,
  MarketIndex,
  MarketPoint,
  MarketSentiment,
  MarketSignalId,
  LevelPath,
  LevelSample,
  MarketLevel,
  MarketLevels,
  MarketWeather,
  MarketWeatherSignal,
  MorningSummaryStatus,
  NewStockThesis,
  OptionSnapshot,
  PerHorizon,
  PriceAlert,
  ReactionMove,
  ReactionStat,
  RecentFiling,
  RecentFilings,
  SentimentIndicator,
  SentimentIndicatorId,
  SentimentSource,
  SentimentSourceId,
  SentimentStatus,
  ShortPosition,
  ShortSaleWindow,
  StockAlerts,
  StockCandle,
  StockConsensus,
  StockCorrelation,
  StockDisclosure,
  StockDisclosureKind,
  StockDisclosureList,
  StockEarningsReactions,
  StockEarningsSurprise,
  StockEvent,
  StockEventList,
  StockEventSource,
  StockFilingDigest,
  StockFilingDigests,
  StockFlows,
  StockFx,
  StockFundamentals,
  StockGrade,
  StockGradeHistory,
  StockGradeList,
  StockGradeOne,
  StockGradeValue,
  StockInsiderTrade,
  StockInsiderTrades,
  StockInstitutions,
  StockInterval,
  StockNewsItem,
  StockNewsList,
  StockOpinion,
  StockOptions,
  StockPeriodReturn,
  StockQuote,
  StockReturnPeriod,
  StockReturns,
  StockSearchResult,
  StockThesis,
  StockValuation,
  SurpriseStat,
  ThesisClose,
  ThesisDirection,
  ThesisScore,
  ThesisScoreGroup,
  ThesisScorecard,
  ThesisTerm,
  ValuationBand,
  ValuationMetric,
  ValuationMetricId,
  ValuationPoint,
  ValuationStatement,
  WatchFigures,
  WatchlistFigures,
  WeeklyAI,
  WeeklyBook,
  WeeklyCount,
  WeeklyMiss,
  WeeklyReview,
  WeeklyReviews,
  WeeklySchedule,
  WeeklyScheduleItem,
  WeeklyTheses,
  WeeklyTrading,
} from './model.ts';
import { isMinuteInterval } from './stocks.ts';

export const STOCKS_NOT_ALLOWED = '이 계정에서는 주식 기능을 쓸 수 없습니다.';
export const STOCKS_NOT_CONFIGURED = '토스증권 Open API가 서버에 설정되지 않았습니다.';

const STOCK_ERRORS: Readonly<Record<number, string>> = {
  403: STOCKS_NOT_ALLOWED,
  503: STOCKS_NOT_CONFIGURED,
};

/** request() with the stock-specific statuses turned into fixed messages; the body is never read. */
async function stocksRequest(path: string, init: RequestInit): Promise<Response> {
  try {
    return await request(`/api/stocks${path}`, init);
  } catch (error) {
    const message = error instanceof ServerError ? STOCK_ERRORS[error.status] : undefined;
    if (message !== undefined) throw new Error(message);
    throw error;
  }
}

async function readStocks(path: string): Promise<unknown> {
  return readJson(await stocksRequest(path, { headers: JSON_HEADERS }));
}

function isCurrency(value: unknown): value is 'KRW' | 'USD' {
  return value === 'KRW' || value === 'USD';
}

function isStockQuote(v: unknown): v is StockQuote {
  return isRecord(v) && typeof v.symbol === 'string' && typeof v.name === 'string' && typeof v.market === 'string' &&
    isCurrency(v.currency) && isNum(v.price) && isNumOrNull(v.previousClose) && isNumOrNull(v.change) &&
    isNumOrNull(v.changeRate) && isStrOrNull(v.at);
}

function isStockCandle(v: unknown): v is StockCandle {
  return isRecord(v) && typeof v.date === 'string' && (v.at === undefined || typeof v.at === 'string') &&
    isNum(v.open) && isNum(v.high) && isNum(v.low) && isNum(v.close) && isNum(v.volume);
}

function isStockSearchResult(v: unknown): v is StockSearchResult {
  return isRecord(v) && typeof v.symbol === 'string' && typeof v.name === 'string' && typeof v.market === 'string';
}

function isIndexClose(v: unknown): v is IndexClose {
  return isRecord(v) && typeof v.date === 'string' && isNum(v.close);
}

function isMarketIndex(v: unknown): v is MarketIndex {
  return isRecord(v) &&
    (v.code === 'KOSPI' || v.code === 'KOSDAQ' || v.code === 'SPX' || v.code === 'COMP' || v.code === 'DJI') &&
    typeof v.name === 'string' && isNumOrNull(v.value) && isNumOrNull(v.change) && isNumOrNull(v.changeRate) &&
    isStrOrNull(v.at) && (v.error === null || v.error === 'not-configured' || v.error === 'upstream') &&
    Array.isArray(v.history) && v.history.every(isIndexClose);
}

/** Also rejects cached lists stored before `history` existed. */
export function isMarketIndexList(v: unknown): v is MarketIndex[] {
  return Array.isArray(v) && v.every(isMarketIndex);
}

function toQuote(q: StockQuote): StockQuote {
  const { symbol, name, market, currency, price, previousClose, change, changeRate, at } = q;
  return { symbol, name, market, currency, price, previousClose, change, changeRate, at };
}

/** GET /api/stocks/watchlist in display order. */
export async function getStockWatchlist(): Promise<string[]> {
  const body = await readStocks('/watchlist');
  if (!isStringArray(body)) throw new Error(BAD_SHAPE);
  return [...body];
}

/** PUT /api/stocks/watchlist replaces the whole list. */
export async function putStockWatchlist(symbols: readonly string[]): Promise<void> {
  await stocksRequest('/watchlist', { method: 'PUT', headers: JSON_BODY_HEADERS, body: JSON.stringify(symbols) });
}

export async function searchStocks(query: string): Promise<StockSearchResult[]> {
  const body = await readStocks(`/search?q=${encodeURIComponent(query)}`);
  if (!Array.isArray(body) || !body.every(isStockSearchResult)) throw new Error(BAD_SHAPE);
  return body.map(({ symbol, name, market }) => ({ symbol, name, market }));
}

export async function getStockQuotes(symbols: readonly string[]): Promise<StockQuote[]> {
  const body = await readStocks(`/quotes?symbols=${encodeURIComponent(symbols.join(','))}`);
  if (!Array.isArray(body) || !body.every(isStockQuote)) throw new Error(BAD_SHAPE);
  return body.map(toQuote);
}

/** GET /api/stocks/names: the Toss names of up to 100 symbols, keyed by symbol; one Toss does not list is left out. */
export async function getStockNames(symbols: readonly string[]): Promise<Record<string, string>> {
  const body = await readStocks(`/names?symbols=${encodeURIComponent(symbols.join(','))}`);
  if (!isRecord(body) || !Object.values(body).every((v) => typeof v === 'string')) throw new Error(BAD_SHAPE);
  return body as Record<string, string>;
}

/** Candles of one symbol; a minute interval covers the newest `days` trading dates (1 to 5). */
export async function getStockCandles(symbol: string, interval: StockInterval, days = 1): Promise<StockCandle[]> {
  const range = isMinuteInterval(interval) ? `&days=${days}` : '';
  const body = await readStocks(
    `/candles?symbol=${encodeURIComponent(symbol)}&interval=${encodeURIComponent(interval)}${range}`,
  );
  if (!Array.isArray(body) || !body.every(isStockCandle)) throw new Error(BAD_SHAPE);
  return body.map(({ date, at, open, high, low, close, volume }) =>
    at === undefined ? { date, open, high, low, close, volume } : { date, at, open, high, low, close, volume });
}

/** GET /api/stocks/live: server-sent `status` and `ticks` events for 1 to 100 symbols. */
export function stockLiveUrl(symbols: readonly string[]): string {
  return `/api/stocks/live?symbols=${encodeURIComponent(symbols.join(','))}`;
}

const LIVE_MODES: readonly unknown[] = ['live', 'delayed', 'poll'];

/** The data of a `status` event, or null for any other shape. */
export function toLiveStatus(data: string): LiveStatus | null {
  let v: unknown;
  try {
    v = JSON.parse(data);
  } catch {
    return null;
  }
  if (!isRecord(v) || !isRecord(v.symbols) || !isRecord(v.delaySeconds)) return null;
  if (!Object.values(v.symbols).every((mode) => LIVE_MODES.includes(mode))) return null;
  const { KR, US } = v.delaySeconds;
  if ((KR !== undefined && !isNum(KR)) || (US !== undefined && !isNum(US))) return null;
  return {
    symbols: v.symbols as LiveStatus['symbols'],
    delaySeconds: { ...(KR === undefined ? {} : { KR }), ...(US === undefined ? {} : { US }) },
  };
}

/** The data of a `ticks` event, or null for any other shape. */
export function toLiveTicks(data: string): LiveTick[] | null {
  let v: unknown;
  try {
    v = JSON.parse(data);
  } catch {
    return null;
  }
  const isTick = (t: unknown): t is LiveTick =>
    isRecord(t) && typeof t.symbol === 'string' && isNum(t.price) && typeof t.at === 'string' && Number.isFinite(Date.parse(t.at)) &&
    (t.volume === undefined || isNum(t.volume));
  return Array.isArray(v) && v.every(isTick)
    ? v.map(({ symbol, price, volume, at }) => (volume === undefined ? { symbol, price, at } : { symbol, price, volume, at }))
    : null;
}

export async function getMarketIndices(): Promise<MarketIndex[]> {
  const body = await readStocks('/indices');
  if (!isMarketIndexList(body)) throw new Error(BAD_SHAPE);
  return body.map(({ code, name, value, change, changeRate, at, error, history }) =>
    ({ code, name, value, change, changeRate, at, error, history: history.map(({ date, close }) => ({ date, close })) }));
}

/** GET /api/stocks/fx: the live won-dollar rate, shared by every stocks account and cached 30 seconds. */
export async function getStockFx(): Promise<StockFx> {
  const body = await readStocks('/fx');
  if (!isRecord(body) || !isNumOrNull(body.usdKrw)) throw new Error(BAD_SHAPE);
  return { usdKrw: body.usdKrw };
}

const EVENT_SOURCES: readonly unknown[] = ['edgar', 'alphavantage', 'dart', 'datagokr', 'toss'];

function isStockEvent(v: unknown): v is StockEvent {
  return isRecord(v) && typeof v.symbol === 'string' && typeof v.name === 'string' &&
    (v.kind === 'earnings' || v.kind === 'dividend' || v.kind === 'lockup') && typeof v.date === 'string' &&
    typeof v.estimated === 'boolean' && (v.timing === null || v.timing === 'pre' || v.timing === 'post') &&
    isNumOrNull(v.amount) && isStrOrNull(v.exDate) && isNumOrNull(v.shares) && EVENT_SOURCES.includes(v.source);
}

function isStockEventSource(v: unknown): v is StockEventSource {
  return isRecord(v) && EVENT_SOURCES.includes(v.id) &&
    (v.status === 'ok' || v.status === 'unconfigured' || v.status === 'pending' || v.status === 'failed') &&
    isStrOrNull(v.updatedAt);
}

export function isStockEventList(v: unknown): v is StockEventList {
  return isRecord(v) && Array.isArray(v.events) && v.events.every(isStockEvent) &&
    Array.isArray(v.sources) && v.sources.every(isStockEventSource);
}

/** GET /api/stocks/events: earnings, dividend and lock-up dates of the watchlist. */
export async function getStockEvents(): Promise<StockEventList> {
  const body = await readStocks('/events');
  if (!isStockEventList(body)) throw new Error(BAD_SHAPE);
  return {
    events: body.events.map(({ symbol, name, kind, date, estimated, timing, amount, exDate, shares, source }) =>
      ({ symbol, name, kind, date, estimated, timing, amount, exDate, shares, source })),
    sources: body.sources.map(({ id, status, updatedAt }) => ({ id, status, updatedAt })),
  };
}

const DAY = /^\d{4}-\d{2}-\d{2}$/;
const CLOCK = /^\d{2}:\d{2}$/;

function isDay(v: unknown): v is string {
  return typeof v === 'string' && DAY.test(v);
}

function isClock(v: unknown): v is string {
  return typeof v === 'string' && CLOCK.test(v);
}

function isMarketCalendarMarket(v: unknown): v is MarketCalendarMarket {
  return isRecord(v) && (v.market === 'KR' || v.market === 'US') && isDay(v.from) && isDay(v.to) &&
    Array.isArray(v.closed) && v.closed.every((c) => isRecord(c) && isDay(c.date) && isStrOrNull(c.name)) && Array.isArray(v.hours) &&
    v.hours.every((h) => isRecord(h) && isDay(h.date) && isClock(h.open) && isClock(h.close)) &&
    isStrOrNull(v.source) && isStrOrNull(v.fetchedAt);
}

function isMarketCalendarEvent(v: unknown): v is MarketCalendarEvent {
  return isRecord(v) && isDay(v.date) && (v.market === 'KR' || v.market === 'US') && v.kind === 'distribution' &&
    typeof v.symbol === 'string' && typeof v.title === 'string' && typeof v.detail === 'string' && typeof v.estimated === 'boolean' &&
    typeof v.source === 'string' && typeof v.fetchedAt === 'string';
}

export function isMarketCalendar(v: unknown): v is MarketCalendar {
  return isRecord(v) && Array.isArray(v.markets) && v.markets.every(isMarketCalendarMarket) && Array.isArray(v.events) &&
    v.events.every(isMarketCalendarEvent);
}

/**
 * GET /api/stocks/market-calendar: the closed weekdays and special hours the server's order sessions use,
 * and the market events it stores (the auto-trading ETFs' projected distribution ex-dates).
 */
export async function getMarketCalendar(): Promise<MarketCalendar> {
  const body = await readStocks('/market-calendar');
  if (!isMarketCalendar(body)) throw new Error(BAD_SHAPE);
  return {
    markets: body.markets.map(({ market, from, to, closed, hours, source, fetchedAt }) => ({
      market, from, to, closed, hours: hours.map(({ date, open, close }) => ({ date, open, close })), source, fetchedAt,
    })),
    events: body.events.map(({ date, market, kind, symbol, title, detail, estimated, source, fetchedAt }) =>
      ({ date, market, kind, symbol, title, detail, estimated, source, fetchedAt })),
  };
}

function isEtfPremium(v: unknown): v is EtfPremium {
  return isRecord(v) && typeof v.symbol === 'string' && typeof v.at === 'string' && (v.navKind === 'inav' || v.navKind === 'nav') &&
    isNum(v.price) && isNum(v.nav) && isNum(v.premium) && isNumOrNull(v.prevNav) && isNumOrNull(v.trackingError);
}

/** GET /api/stocks/etf-premium: a domestic ETF's price against its NAV, read from KIS; none for a symbol that is not an ETF. */
export async function getEtfPremium(symbol: string): Promise<EtfPremiumAnswer> {
  const body = await readStocks(`/etf-premium?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || typeof body.configured !== 'boolean' || typeof body.etf !== 'boolean' ||
    !(body.premium === null || isEtfPremium(body.premium))) throw new Error(BAD_SHAPE);
  const p = body.premium;
  return {
    symbol: body.symbol, configured: body.configured, etf: body.etf,
    premium: p === null ? null : { symbol: p.symbol, at: p.at, navKind: p.navKind, price: p.price, nav: p.nav, premium: p.premium,
      prevNav: p.prevNav, trackingError: p.trackingError },
  };
}

const MARKET_SIGNALS: readonly MarketSignalId[] = ['curve', 'highYield', 'vix', 'us10y'];

function isMarketPoint(v: unknown): v is MarketPoint {
  return isRecord(v) && typeof v.date === 'string' && isNum(v.value);
}

function isMarketWeatherSignal(v: unknown): v is MarketWeatherSignal {
  return isRecord(v) && MARKET_SIGNALS.includes(v.id as MarketSignalId) && typeof v.series === 'string' &&
    isNumOrNull(v.value) && isStrOrNull(v.date) && isNumOrNull(v.change) && isNum(v.threshold) &&
    (v.risk === null || typeof v.risk === 'boolean') && Array.isArray(v.history) && v.history.every(isMarketPoint);
}

export function isMarketWeather(v: unknown): v is MarketWeather {
  return isRecord(v) && (v.status === 'ok' || v.status === 'unconfigured' || v.status === 'pending' || v.status === 'failed') &&
    (v.weather === null || v.weather === 'clear' || v.weather === 'partly-cloudy' || v.weather === 'rain') &&
    isNum(v.risks) && isStrOrNull(v.updatedAt) && Array.isArray(v.signals) &&
    v.signals.length === MARKET_SIGNALS.length && v.signals.every((s, i) => isMarketWeatherSignal(s) && s.id === MARKET_SIGNALS[i]);
}

/** GET /api/stocks/market-weather: the stored FRED signals and the weather they give. */
export async function getMarketWeather(): Promise<MarketWeather> {
  const body = await readStocks('/market-weather');
  if (!isMarketWeather(body)) throw new Error(BAD_SHAPE);
  return {
    status: body.status,
    weather: body.weather,
    risks: body.risks,
    updatedAt: body.updatedAt,
    signals: body.signals.map(({ id, series, value, date, change, threshold, risk, history }) =>
      ({ id, series, value, date, change, threshold, risk, history: history.map(({ date, value }) => ({ date, value })) })),
  };
}

function isLevelSample(v: unknown): v is LevelSample {
  return isRecord(v) && isNum(v.months) && isNum(v.periods) && isNumOrNull(v.mean) && isNumOrNull(v.up);
}

function isLevelPath(v: unknown): v is LevelPath {
  return isRecord(v) && isNumOrNull(v.yearly) && isNumOrNull(v.drawdown);
}

function isMarketLevel(v: unknown): v is MarketLevel {
  return isRecord(v) && (v.code === 'SPX' || v.code === 'KOSPI') && isStrOrNull(v.date) &&
    (v.state === null || v.state === 'hot' || v.state === 'normal' || v.state === 'below') &&
    isNumOrNull(v.gap) && isNumOrNull(v.yearReturn) && isNum(v.days) &&
    (v.pastStatus === 'ok' || v.pastStatus === 'pending' || v.pastStatus === 'failed') &&
    (v.past === null || (isRecord(v.past) && typeof v.past.from === 'string' && typeof v.past.through === 'string' &&
      typeof v.past.dividends === 'boolean' && isLevelSample(v.past.same) && isLevelSample(v.past.all) &&
      isLevelPath(v.past.sold) && isLevelPath(v.past.held)));
}

/** GET /api/stocks/market-level: where the S&P 500 and the KOSPI stand, and what followed such month ends. */
export async function getMarketLevels(): Promise<MarketLevels> {
  const body = await readStocks('/market-level');
  if (!isRecord(body) || !isNum(body.averageDays) || !isNum(body.overheat) || !Array.isArray(body.indices) ||
    !body.indices.every(isMarketLevel)) throw new Error(BAD_SHAPE);
  return { averageDays: body.averageDays, overheat: body.overheat, indices: body.indices };
}

const SENTIMENT_SOURCES: readonly SentimentSourceId[] = ['datagokr-options', 'datagokr-index', 'kis', 'fred', 'ecos'];
const SENTIMENT_STATUSES: readonly SentimentStatus[] = ['ok', 'unconfigured', 'unregistered', 'pending', 'failed'];
const SENTIMENT_INDICATORS: readonly SentimentIndicatorId[] =
  ['putCallVolume', 'putCallOpenInterest', 'vkospi', 'atmIv', 'vxn', 'dram', 'flash', 'stockIv'];

function isSentimentSource(v: unknown): v is SentimentSource {
  return isRecord(v) && SENTIMENT_SOURCES.includes(v.id as SentimentSourceId) &&
    SENTIMENT_STATUSES.includes(v.status as SentimentStatus) && isStrOrNull(v.updatedAt);
}

function isSentimentIndicator(v: unknown): v is SentimentIndicator {
  return isRecord(v) && SENTIMENT_INDICATORS.includes(v.id as SentimentIndicatorId) &&
    SENTIMENT_SOURCES.includes(v.source as SentimentSourceId) && typeof v.series === 'string' && isStrOrNull(v.symbol) &&
    Array.isArray(v.history) && v.history.every(isMarketPoint);
}

/** GET /api/stocks/sentiment: the stored auxiliary indicators and each source's status. */
export async function getMarketSentiment(): Promise<MarketSentiment> {
  const body = await readStocks('/sentiment');
  if (!isRecord(body) || !Array.isArray(body.sources) || !body.sources.every(isSentimentSource) ||
    !Array.isArray(body.indicators) || !body.indicators.every(isSentimentIndicator)) throw new Error(BAD_SHAPE);
  return {
    sources: body.sources.map(({ id, status, updatedAt }) => ({ id, status, updatedAt })),
    indicators: body.indicators.map(({ id, source, series, symbol, history }) =>
      ({ id, source, series, symbol, history: history.map(({ date, value }) => ({ date, value })) })),
  };
}

const MARKET_FLOW_SOURCES: readonly MarketFlowSourceId[] = ['kis', 'toss', 'kofia', 'fred', 'yahoo'];
const MARKET_FLOW_IDS: readonly MarketFlowId[] = [
  'individual', 'foreigner', 'institution', 'otherCorporation', 'pensionFund', 'financialInvestment', 'trust',
  'privateEquityFund', 'insurance', 'bank', 'otherFinancialInstitution', 'programArbitrage', 'programNonArbitrage',
  'futuresOpenInterest', 'futuresFrontOpenInterest', 'futuresBasis', 'futuresTheoreticalBasis', 'futuresGap',
  'creditLoan', 'investorDeposit', 'unsettled', 'forcedSale', 'forcedSaleShare', 'dxy', 'dollarBroad', 'etfShares', 'etfFlow',
];

function isMarketFlowSource(v: unknown): v is MarketFlowSource {
  return isRecord(v) && MARKET_FLOW_SOURCES.includes(v.id as MarketFlowSourceId) &&
    SENTIMENT_STATUSES.includes(v.status as SentimentStatus) && isStrOrNull(v.updatedAt);
}

function isMarketFlowSeries(v: unknown): v is MarketFlowSeries {
  return isRecord(v) && MARKET_FLOW_IDS.includes(v.id as MarketFlowId) &&
    (v.market === '' || v.market === 'KOSPI' || v.market === 'KOSDAQ') && isStrOrNull(v.symbol) && isStrOrNull(v.name) &&
    MARKET_FLOW_SOURCES.includes(v.source as MarketFlowSourceId) && isStrOrNull(v.updatedAt) &&
    Array.isArray(v.history) && v.history.every(isMarketPoint);
}

/** GET /api/stocks/market-flows: the stored market-wide flows and each source's status; never waits for a source. */
export async function getMarketFlows(): Promise<MarketFlows> {
  const body = await readStocks('/market-flows');
  if (!isRecord(body) || !Array.isArray(body.sources) || !body.sources.every(isMarketFlowSource) ||
    !Array.isArray(body.series) || !body.series.every(isMarketFlowSeries)) throw new Error(BAD_SHAPE);
  return {
    sources: body.sources.map(({ id, status, updatedAt }) => ({ id, status, updatedAt })),
    series: body.series.map(({ id, market, symbol, name, source, updatedAt, history }) =>
      ({ id, market, symbol, name, source, updatedAt, history: history.map(({ date, value }) => ({ date, value })) })),
  };
}

function isStockNewsItem(v: unknown): v is StockNewsItem {
  return isRecord(v) && typeof v.id === 'string' && typeof v.symbol === 'string' && typeof v.name === 'string' &&
    typeof v.title === 'string' && typeof v.press === 'string' && typeof v.at === 'string' && Number.isFinite(Date.parse(v.at));
}

/** GET /api/stocks/news: headlines of symbol, or of every symbol the account tracks when omitted. */
export async function getStockNews(symbol?: string): Promise<StockNewsList> {
  const body = await readStocks(symbol === undefined ? '/news' : `/news?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.configured !== 'boolean' || typeof body.tracked !== 'boolean' ||
    !isStrOrNull(body.fetchedAt) || !Array.isArray(body.items) || !body.items.every(isStockNewsItem)) throw new Error(BAD_SHAPE);
  return {
    configured: body.configured,
    tracked: body.tracked,
    fetchedAt: body.fetchedAt,
    items: body.items.map(({ id, symbol, name, title, press, at }) => ({ id, symbol, name, title, press, at })),
  };
}

const DISCLOSURE_KINDS: readonly StockDisclosureKind[] = ['earnings', 'periodic', 'current', 'ownership', 'other'];

function isStockDisclosure(v: unknown): v is StockDisclosure {
  return isRecord(v) && typeof v.id === 'string' && typeof v.date === 'string' && isStrOrNull(v.at) &&
    DISCLOSURE_KINDS.includes(v.kind as StockDisclosureKind) && typeof v.title === 'string' && typeof v.form === 'string' &&
    isStrOrNull(v.url) && typeof v.estimated === 'boolean' && (v.timing === null || v.timing === 'pre' || v.timing === 'post') &&
    (v.source === 'dart' || v.source === 'edgar' || v.source === 'alphavantage') && typeof v.important === 'boolean';
}

/** GET /api/stocks/disclosures: the DART or EDGAR filing timeline of one symbol, fetched on demand by the server. */
export async function getStockDisclosures(symbol: string): Promise<StockDisclosureList> {
  const body = await readStocks(`/disclosures?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || (body.source !== 'dart' && body.source !== 'edgar') ||
    (body.status !== 'ok' && body.status !== 'failed' && body.status !== 'unconfigured' && body.status !== 'nofiler') ||
    !isStrOrNull(body.fetchedAt) || !Array.isArray(body.items) || !body.items.every(isStockDisclosure)) throw new Error(BAD_SHAPE);
  return {
    symbol: body.symbol,
    source: body.source,
    status: body.status,
    fetchedAt: body.fetchedAt,
    items: body.items.map(({ id, date, at, kind, title, form, url, estimated, timing, source, important }) =>
      ({ id, date, at, kind, title, form, url, estimated, timing, source, important })),
  };
}

function isWatchFigures(v: unknown): v is WatchFigures {
  return isRecord(v) && typeof v.symbol === 'string' && isCurrency(v.currency) && isNumOrNull(v.marketCap) &&
    isStrOrNull(v.capDate) && Array.isArray(v.closes) && v.closes.every(isMarketPoint);
}

export function isWatchlistFigures(v: unknown): v is WatchlistFigures {
  return isRecord(v) && typeof v.configured === 'boolean' && Array.isArray(v.items) && v.items.every(isWatchFigures);
}

/** GET /api/stocks/watchlist/figures: each watchlist symbol's stored market cap and last month of closes. */
export async function getWatchlistFigures(): Promise<WatchlistFigures> {
  const body = await readStocks('/watchlist/figures');
  if (!isWatchlistFigures(body)) throw new Error(BAD_SHAPE);
  return {
    configured: body.configured,
    items: body.items.map(({ symbol, currency, marketCap, capDate, closes }) =>
      ({ symbol, currency, marketCap, capDate, closes: closes.map(({ date, value }) => ({ date, value })) })),
  };
}

function toRecentFiling(v: unknown): RecentFiling | null {
  if (!isRecord(v) || typeof v.symbol !== 'string' || typeof v.name !== 'string' || typeof v.date !== 'string') return null;
  const { symbol, name, date } = v;
  if (v.report === null && v.changes === 0 && isStockDisclosure(v.filing)) {
    const { id, at, kind, title, form, url, estimated, timing, source, important } = v.filing;
    return { symbol, name, date, report: null, changes: 0, filing: { id, date: v.filing.date, at, kind, title, form, url, estimated, timing, source, important } };
  }
  const report = v.filing === null && isNum(v.changes) && v.changes > 0 ? toConsensusChange(v.report) : null;
  return report === null ? null : { symbol, name, date, filing: null, report, changes: v.changes as number };
}

/** GET /api/stocks/recent-filings: the watchlist's stored filings and broker report changes of the last week. */
export async function getRecentFilings(): Promise<RecentFilings> {
  const body = await readStocks('/recent-filings');
  if (!isRecord(body) || typeof body.dart !== 'boolean' || typeof body.consensus !== 'boolean' || !Array.isArray(body.items)) {
    throw new Error(BAD_SHAPE);
  }
  const items = body.items.map(toRecentFiling);
  if (items.includes(null)) throw new Error(BAD_SHAPE);
  return { dart: body.dart, consensus: body.consensus, items: items as RecentFiling[] };
}

function isDigestFiling(v: unknown): v is DigestFiling {
  return isRecord(v) && typeof v.id === 'string' && typeof v.date === 'string' && typeof v.title === 'string' &&
    typeof v.form === 'string' && isStrOrNull(v.url);
}

function isStockFilingDigest(v: unknown): v is StockFilingDigest {
  return isRecord(v) && typeof v.date === 'string' && typeof v.createdAt === 'string' && typeof v.model === 'string' &&
    isStringArray(v.lines) && Array.isArray(v.filings) && v.filings.every(isDigestFiling);
}

/** GET /api/stocks/filing-digests: the stored AI summaries of one symbol's filings, newest first. */
export async function getStockFilingDigests(symbol: string): Promise<StockFilingDigests> {
  const body = await readStocks(`/filing-digests?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || (body.status !== 'ok' && body.status !== 'unconfigured') ||
    typeof body.covered !== 'boolean' || !Array.isArray(body.items) || !body.items.every(isStockFilingDigest)) throw new Error(BAD_SHAPE);
  return {
    symbol: body.symbol,
    status: body.status,
    covered: body.covered,
    items: body.items.map(({ date, createdAt, model, lines, filings }) => ({
      date, createdAt, model, lines: [...lines],
      filings: filings.map(({ id, date, title, form, url }) => ({ id, date, title, form, url })),
    })),
  };
}

function isReactionMove(v: unknown): v is ReactionMove {
  return isRecord(v) && typeof v.date === 'string' && isNum(v.change) && isNumOrNull(v.index) && isNumOrNull(v.excess);
}

function isEarningsReaction(v: unknown): v is EarningsReaction {
  return isRecord(v) && typeof v.date === 'string' && (v.timing === null || v.timing === 'pre' || v.timing === 'post') &&
    (v.source === 'dart' || v.source === 'edgar' || v.source === 'alphavantage') && isStrOrNull(v.base) &&
    (v.prices === null || v.prices === 'yahoo' || v.prices === 'toss') &&
    Array.isArray(v.moves) && v.moves.every((m) => m === null || isReactionMove(m));
}

function isReactionStat(v: unknown): v is ReactionStat {
  return isRecord(v) && isNum(v.days) && isNum(v.count) && isNum(v.up) && isNumOrNull(v.mean) && isNumOrNull(v.median) &&
    isNumOrNull(v.meanAbs) && isNum(v.excessCount) && isNum(v.beat) && isNumOrNull(v.meanExcess);
}

/** GET /api/stocks/earnings-reaction: the price reaction after each past earnings release of one symbol. */
export async function getStockEarningsReactions(symbol: string): Promise<StockEarningsReactions> {
  const body = await readStocks(`/earnings-reaction?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || (body.source !== 'dart' && body.source !== 'edgar') ||
    (body.status !== 'ok' && body.status !== 'failed' && body.status !== 'unconfigured' && body.status !== 'nofiler') ||
    (body.index !== 'KOSPI' && body.index !== 'KOSDAQ' && body.index !== 'SPX') ||
    !Array.isArray(body.horizons) || !body.horizons.every(isNum) ||
    !Array.isArray(body.releases) || !body.releases.every(isEarningsReaction) ||
    !Array.isArray(body.stats) || !body.stats.every(isReactionStat)) throw new Error(BAD_SHAPE);
  const horizons = body.horizons;
  if (body.stats.length !== horizons.length || !body.releases.every((r) => r.moves.length === horizons.length)) throw new Error(BAD_SHAPE);
  return {
    symbol: body.symbol,
    source: body.source,
    status: body.status,
    index: body.index,
    horizons: body.horizons,
    releases: body.releases.map(({ date, timing, source, base, prices, moves }) => ({
      date, timing, source, base, prices,
      moves: moves.map((m) => (m === null ? null : { date: m.date, change: m.change, index: m.index, excess: m.excess })),
    })),
    stats: body.stats.map(({ days, count, up, mean, median, meanAbs, excessCount, beat, meanExcess }) =>
      ({ days, count, up, mean, median, meanAbs, excessCount, beat, meanExcess })),
  };
}

function isEarningsSurprise(v: unknown): v is EarningsSurprise {
  return isRecord(v) && typeof v.quarter === 'string' && isStrOrNull(v.date) &&
    (v.timing === null || v.timing === 'pre' || v.timing === 'post') && isNumOrNull(v.estimate) && isNumOrNull(v.reported) &&
    isNumOrNull(v.reportedSurprise) && isNumOrNull(v.actual) && typeof v.actualDerived === 'boolean' &&
    isStrOrNull(v.actualFiled) && isNumOrNull(v.actualSurprise);
}

function isSurpriseStat(v: unknown): v is SurpriseStat {
  return isRecord(v) && (v.basis === 'gaap' || v.basis === 'adjusted') && isNum(v.count) && isNum(v.beat) && isNum(v.miss) &&
    isNumOrNull(v.mean) && isNumOrNull(v.median);
}

const SURPRISE_STATUSES: readonly StockEarningsSurprise['status'][] = ['ok', 'pending', 'failed', 'unconfigured'];

/** GET /api/stocks/earnings-surprise: each quarter's EPS against the analysts' estimate, for a US watchlist symbol. */
export async function getStockEarningsSurprise(symbol: string): Promise<StockEarningsSurprise> {
  const body = await readStocks(`/earnings-surprise?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || typeof body.covered !== 'boolean' || typeof body.tracked !== 'boolean' ||
    !SURPRISE_STATUSES.includes(body.status as StockEarningsSurprise['status']) ||
    !isStrOrNull(body.estimatesAt) || !isStrOrNull(body.actualsAt) ||
    !Array.isArray(body.quarters) || !body.quarters.every(isEarningsSurprise) ||
    !Array.isArray(body.stats) || !body.stats.every(isSurpriseStat)) throw new Error(BAD_SHAPE);
  return {
    symbol: body.symbol,
    covered: body.covered,
    tracked: body.tracked,
    status: body.status as StockEarningsSurprise['status'],
    estimatesAt: body.estimatesAt,
    actualsAt: body.actualsAt,
    quarters: body.quarters.map(({ quarter, date, timing, estimate, reported, reportedSurprise, actual, actualDerived, actualFiled, actualSurprise }) =>
      ({ quarter, date, timing, estimate, reported, reportedSurprise, actual, actualDerived, actualFiled, actualSurprise })),
    stats: body.stats.map(({ basis, count, beat, miss, mean, median }) => ({ basis, count, beat, miss, mean, median })),
  };
}

function isOptionSnapshot(v: unknown): v is OptionSnapshot {
  return isRecord(v) && typeof v.date === 'string' && isNum(v.price) && isNum(v.iv) && isNumOrNull(v.skew) &&
    isStrOrNull(v.earningsDate) && typeof v.earningsEstimated === 'boolean' && isNumOrNull(v.move) && isStrOrNull(v.moveExpiry);
}

/** GET /api/stocks/options: the stored daily option metrics of one US symbol, oldest first. */
export async function getStockOptions(symbol: string): Promise<StockOptions> {
  const body = await readStocks(`/options?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || typeof body.covered !== 'boolean' || typeof body.tracked !== 'boolean' ||
    !Array.isArray(body.snapshots) || !body.snapshots.every(isOptionSnapshot)) throw new Error(BAD_SHAPE);
  return {
    symbol: body.symbol,
    covered: body.covered,
    tracked: body.tracked,
    snapshots: body.snapshots.map(({ date, price, iv, skew, earningsDate, earningsEstimated, move, moveExpiry }) =>
      ({ date, price, iv, skew, earningsDate, earningsEstimated, move, moveExpiry })),
  };
}

const VALUATION_METRICS: readonly ValuationMetricId[] = ['per', 'pbr', 'psr', 'evEbitda'];
const VALUATION_MISSING: readonly ValuationMetric['missing'][] = [null, 'no-data', 'deficit', 'impaired', 'negative-ev'];
const VALUATION_STATUSES: readonly StockValuation['status'][] = ['ok', 'pending', 'failed', 'unconfigured'];

function isValuationBand(v: unknown): v is ValuationBand {
  return isRecord(v) && isNum(v.years) && isStrOrNull(v.from) && isNum(v.days) && isNumOrNull(v.p10) && isNumOrNull(v.p25) &&
    isNumOrNull(v.p50) && isNumOrNull(v.p75) && isNumOrNull(v.p90) && isNumOrNull(v.rank);
}

function isValuationMetric(v: unknown): v is ValuationMetric {
  return isRecord(v) && VALUATION_METRICS.includes(v.id as ValuationMetricId) && isNumOrNull(v.current) &&
    VALUATION_MISSING.includes(v.missing as ValuationMetric['missing']) && Array.isArray(v.bands) && v.bands.every(isValuationBand);
}

function isValuationPoint(v: unknown): v is ValuationPoint {
  return isRecord(v) && typeof v.date === 'string' && isNumOrNull(v.per) && isNumOrNull(v.pbr) && isNumOrNull(v.psr) &&
    isNumOrNull(v.evEbitda);
}

function isValuationQuarter(v: unknown): v is StockValuation['quarter'] {
  return v === null || isRecord(v) && typeof v.end === 'string' && typeof v.filed === 'string';
}

function isValuationStatement(v: unknown): v is ValuationStatement {
  return isRecord(v) && typeof v.end === 'string' && typeof v.filed === 'string' && isNumOrNull(v.revenue) &&
    isNumOrNull(v.operatingIncome) && isNumOrNull(v.netIncome) && isNumOrNull(v.equity);
}

/** GET /api/stocks/valuation: a watchlist symbol's PER, PBR, PSR and EV/EBITDA against their five- and ten-year bands. */
export async function getStockValuation(symbol: string): Promise<StockValuation> {
  const body = await readStocks(`/valuation?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || (body.currency !== 'KRW' && body.currency !== 'USD') ||
    typeof body.tracked !== 'boolean' || !VALUATION_STATUSES.includes(body.status as StockValuation['status']) ||
    (body.source !== 'edgar' && body.source !== 'dart') || !isStrOrNull(body.fetchedAt) || !isNum(body.quarters) ||
    (body.priceSource !== null && body.priceSource !== 'yahoo' && body.priceSource !== 'toss') || !isStrOrNull(body.date) ||
    !isValuationQuarter(body.quarter) || !Array.isArray(body.metrics) || !body.metrics.every(isValuationMetric) ||
    !Array.isArray(body.series) || !body.series.every(isValuationPoint) ||
    !Array.isArray(body.statements) || !body.statements.every(isValuationStatement)) throw new Error(BAD_SHAPE);
  const quarter = body.quarter;
  return {
    symbol: body.symbol,
    currency: body.currency,
    tracked: body.tracked,
    status: body.status as StockValuation['status'],
    source: body.source,
    fetchedAt: body.fetchedAt,
    quarters: body.quarters,
    priceSource: body.priceSource,
    date: body.date,
    quarter: quarter === null ? null : { end: quarter.end, filed: quarter.filed },
    metrics: body.metrics.map(({ id, current, missing, bands }) => ({
      id,
      current,
      missing,
      bands: bands.map(({ years, from, days, p10, p25, p50, p75, p90, rank }) => ({ years, from, days, p10, p25, p50, p75, p90, rank })),
    })),
    series: body.series.map(({ date, per, pbr, psr, evEbitda }) => ({ date, per, pbr, psr, evEbitda })),
    statements: body.statements.map(({ end, filed, revenue, operatingIncome, netIncome, equity }) =>
      ({ end, filed, revenue, operatingIncome, netIncome, equity })),
  };
}

function isInsiderTrade(v: unknown): v is StockInsiderTrade {
  return isRecord(v) && typeof v.filingId === 'string' && (v.form === '4' || v.form === 'elestock' || v.form === 'majorstock') &&
    typeof v.filed === 'string' && typeof v.date === 'string' && typeof v.name === 'string' && typeof v.role === 'string' &&
    (v.side === 'buy' || v.side === 'sell') && typeof v.code === 'string' && typeof v.openMarket === 'boolean' && isNum(v.shares) &&
    isNumOrNull(v.price) && isNumOrNull(v.ownedAfter) && typeof v.plan === 'boolean' && typeof v.url === 'string';
}

function isInsiderSummary(v: unknown): v is InsiderSummary {
  return isRecord(v) && isNum(v.days) && isNum(v.buys) && isNum(v.sells) && isNum(v.buyers) && isNum(v.sellers) &&
    isNum(v.boughtShares) && isNum(v.soldShares) && isNum(v.boughtValue) && isNum(v.soldValue) && isNum(v.unpriced);
}

const INSIDER_STATUSES: readonly StockInsiderTrades['status'][] = ['ok', 'pending', 'failed', 'unconfigured', 'nofiler'];

/** GET /api/stocks/insiders: the Form 4 or DART insider and major-holder trades of a watchlist symbol. */
export async function getStockInsiders(symbol: string): Promise<StockInsiderTrades> {
  const body = await readStocks(`/insiders?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || (body.source !== 'dart' && body.source !== 'edgar') ||
    !isCurrency(body.currency) || typeof body.tracked !== 'boolean' ||
    !INSIDER_STATUSES.includes(body.status as StockInsiderTrades['status']) || !isStrOrNull(body.fetchedAt) || !isNum(body.pending) ||
    !Array.isArray(body.summaries) || !body.summaries.every(isInsiderSummary) ||
    !Array.isArray(body.trades) || !body.trades.every(isInsiderTrade)) throw new Error(BAD_SHAPE);
  return {
    symbol: body.symbol,
    source: body.source,
    currency: body.currency,
    tracked: body.tracked,
    status: body.status as StockInsiderTrades['status'],
    fetchedAt: body.fetchedAt,
    pending: body.pending,
    summaries: body.summaries.map(({ days, buys, sells, buyers, sellers, boughtShares, soldShares, boughtValue, soldValue, unpriced }) =>
      ({ days, buys, sells, buyers, sellers, boughtShares, soldShares, boughtValue, soldValue, unpriced })),
    trades: body.trades.map(({ filingId, form, filed, date, name, role, side, code, openMarket, shares, price, ownedAfter, plan, url }) =>
      ({ filingId, form, filed, date, name, role, side, code, openMarket, shares, price, ownedAfter, plan, url })),
  };
}

function isInstitutionQuarter(v: unknown): v is InstitutionQuarter {
  return isRecord(v) && typeof v.period === 'string' && typeof v.filed === 'string' && isStrOrNull(v.amendedAt) && isNum(v.value) &&
    isNum(v.positions) && typeof v.url === 'string';
}

const INSTITUTION_CHANGES: readonly InstitutionHolding['change'][] = ['new', 'added', 'reduced', 'same', 'exited', ''];

function isInstitutionHolding(v: unknown): v is InstitutionHolding {
  return isRecord(v) && typeof v.issuer === 'string' && typeof v.class === 'string' && typeof v.cusip === 'string' &&
    (v.putCall === '' || v.putCall === 'put' || v.putCall === 'call') && isStringArray(v.symbols) && isNum(v.rank) &&
    isNum(v.shares) && (v.shareType === 'SH' || v.shareType === 'PRN') && isNum(v.value) &&
    Array.isArray(v.weights) && v.weights.every(isNumOrNull) && isNumOrNull(v.prevShares) &&
    INSTITUTION_CHANGES.includes(v.change as InstitutionHolding['change']);
}

const INSTITUTION_STATUSES: readonly InstitutionManager['status'][] = ['ok', 'pending', 'failed', 'nofilings'];

function isInstitutionManager(v: unknown): v is InstitutionManager {
  return isRecord(v) && isNum(v.cik) && typeof v.name === 'string' &&
    INSTITUTION_STATUSES.includes(v.status as InstitutionManager['status']) && isStrOrNull(v.fetchedAt) && isNum(v.pending) &&
    isStrOrNull(v.nextPeriod) && isStrOrNull(v.nextDue) && Array.isArray(v.quarters) && v.quarters.every(isInstitutionQuarter) &&
    Array.isArray(v.holdings) && v.holdings.every(isInstitutionHolding) && Array.isArray(v.exited) && v.exited.every(isInstitutionHolding);
}

function institutionHolding(h: InstitutionHolding): InstitutionHolding {
  const { issuer, class: cls, cusip, putCall, symbols, rank, shares, shareType, value, weights, prevShares, change } = h;
  return { issuer, class: cls, cusip, putCall, symbols, rank, shares, shareType, value, weights, prevShares, change };
}

/** GET /api/stocks/institutions: the 13F holdings of the followed managers, with the watchlist's positions. */
export async function getStockInstitutions(): Promise<StockInstitutions> {
  const body = await readStocks('/institutions');
  if (!isRecord(body) || typeof body.configured !== 'boolean' || typeof body.matched !== 'boolean' ||
    !Array.isArray(body.managers) || !body.managers.every(isInstitutionManager)) throw new Error(BAD_SHAPE);
  return {
    configured: body.configured,
    matched: body.matched,
    managers: body.managers.map(({ cik, name, status, fetchedAt, pending, nextPeriod, nextDue, quarters, holdings, exited }) => ({
      cik, name, status, fetchedAt, pending, nextPeriod, nextDue,
      quarters: quarters.map(({ period, filed, amendedAt, value, positions, url }) => ({ period, filed, amendedAt, value, positions, url })),
      holdings: holdings.map(institutionHolding),
      exited: exited.map(institutionHolding),
    })),
  };
}

const STOCK_OPINIONS: readonly StockOpinion[] = ['strong-sell', 'sell', 'hold', 'buy', 'strong-buy'];

function isOpinion(v: unknown): v is StockOpinion {
  return STOCK_OPINIONS.includes(v as StockOpinion);
}

function isOpinionOrNull(v: unknown): v is StockOpinion | null {
  return v === null || isOpinion(v);
}

function isBrokerConsensus(v: unknown): v is BrokerConsensus {
  return isRecord(v) && typeof v.broker === 'string' && isOpinionOrNull(v.opinion) && isNumOrNull(v.targetPrice) &&
    isStrOrNull(v.reportDate);
}

function isConsensusSnapshot(v: unknown): v is ConsensusSnapshot {
  return isRecord(v) && typeof v.date === 'string' && typeof v.source === 'string' && isOpinionOrNull(v.opinion) &&
    isNumOrNull(v.targetPrice) && isNumOrNull(v.eps12m) && Array.isArray(v.brokers) && v.brokers.every(isBrokerConsensus);
}

function toConsensusChange(v: unknown): ConsensusChange | null {
  if (!isRecord(v) || typeof v.date !== 'string' || !isStrOrNull(v.broker) ||
    (v.direction !== 'up' && v.direction !== 'down')) return null;
  const { date, broker, direction } = v;
  if (v.field === 'opinion' && isOpinion(v.from) && isOpinion(v.to)) {
    return { date, broker, direction, field: 'opinion', from: v.from, to: v.to };
  }
  if ((v.field === 'target' || v.field === 'eps') && isNum(v.from) && isNum(v.to)) {
    return { date, broker, direction, field: v.field, from: v.from, to: v.to };
  }
  return null;
}

/** GET /api/stocks/consensus: stored broker consensus of one symbol; never calls a broker. */
export async function getStockConsensus(symbol: string): Promise<StockConsensus> {
  const body = await readStocks(`/consensus?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || !isCurrency(body.currency) ||
    typeof body.configured !== 'boolean' || typeof body.covered !== 'boolean' ||
    !(body.latest === null || isConsensusSnapshot(body.latest)) ||
    !Array.isArray(body.epsHistory) || !Array.isArray(body.changes)) throw new Error(BAD_SHAPE);
  const epsHistory = body.epsHistory.map((p: unknown) =>
    isRecord(p) && typeof p.date === 'string' && isNum(p.value) ? { date: p.date, value: p.value } : null);
  const changes = body.changes.map(toConsensusChange);
  if (epsHistory.includes(null) || changes.includes(null)) throw new Error(BAD_SHAPE);
  const latest = body.latest;
  return {
    symbol: body.symbol,
    currency: body.currency,
    configured: body.configured,
    covered: body.covered,
    latest: latest === null ? null : {
      date: latest.date,
      source: latest.source,
      opinion: latest.opinion,
      targetPrice: latest.targetPrice,
      eps12m: latest.eps12m,
      brokers: latest.brokers.map(({ broker, opinion, targetPrice, reportDate }) => ({ broker, opinion, targetPrice, reportDate })),
    },
    epsHistory: epsHistory.filter((p) => p !== null),
    changes: changes.filter((c) => c !== null),
  };
}

const GRADE_FACTORS: readonly GradeFactorId[] = ['momentum', 'revision', 'value', 'quality', 'flow'];
const GRADE_METRICS: readonly GradeMetric[] = [
  'return12m1m', 'earningsYield', 'eps12m', 'epsTrailing', 'roe', 'epsRevision', 'targetRevision',
  'netBuy20d', 'netBuy5d', 'shortShare20d', 'shortShare5d',
];

function isGradeValue(v: unknown): v is StockGradeValue {
  return Number.isInteger(v) && (v as number) >= -2 && (v as number) <= 2;
}

function isGradeBasis(v: unknown): v is GradeBasis {
  return v === 'peers' || v === 'history' || v === 'universe';
}

function toGradePoint(v: unknown): GradePoint | null {
  return isRecord(v) && typeof v.date === 'string' && isGradeValue(v.grade) ? { date: v.date, grade: v.grade } : null;
}

const GRADE_STATUSES: readonly GradeFactor['status'][] = ['ok', 'accumulating', 'no-data', 'no-source'];

/**
 * A grade factor; `remaining` and `waitFor` are absent from grades cached before the accumulating
 * status, `graded` from those cached before grade model 6, which averaged every factor.
 */
function toGradeFactor(v: unknown, id: GradeFactorId): GradeFactor | null {
  if (!isRecord(v) || v.id !== id || !GRADE_STATUSES.includes(v.status as GradeFactor['status']) ||
    !isNumOrNull(v.percentile) || !(v.basis === null || isGradeBasis(v.basis)) || !isRecord(v.metrics) ||
    (v.status === 'ok') !== (v.percentile !== null && v.basis !== null)) return null;
  const remaining = v.remaining ?? null;
  const waitFor = v.waitFor ?? null;
  const graded = v.graded ?? true;
  if (!isNumOrNull(remaining) || !(waitFor === null || waitFor === 'history' || waitFor === 'input') ||
    (v.status === 'accumulating') !== (remaining !== null && waitFor !== null) || typeof graded !== 'boolean') return null;
  const metrics: GradeFactor['metrics'] = {};
  for (const [name, value] of Object.entries(v.metrics)) {
    if (!GRADE_METRICS.includes(name as GradeMetric) || !isNum(value)) return null;
    metrics[name as GradeMetric] = value;
  }
  return {
    id, graded, status: v.status as GradeFactor['status'], percentile: v.percentile, basis: v.basis, metrics, remaining, waitFor,
  };
}

function toStockGrade(v: unknown): StockGrade | null {
  if (!isRecord(v) || typeof v.symbol !== 'string' || typeof v.date !== 'string' || !isGradeValue(v.grade) ||
    !isNum(v.score) || !isGradeBasis(v.basis) || !isNumOrNull(v.rank) || !isNum(v.count) ||
    !isNumOrNull(v.nextUp) || !isNumOrNull(v.fallBelow) ||
    !(v.direction === null || v.direction === 'up' || v.direction === 'down' || v.direction === 'same') ||
    !Array.isArray(v.factors) || v.factors.length !== GRADE_FACTORS.length) return null;
  const monthAgo = v.monthAgo === null ? null : toGradePoint(v.monthAgo);
  const factors = GRADE_FACTORS.map((id, i) => toGradeFactor((v.factors as unknown[])[i], id));
  if ((v.monthAgo !== null && monthAgo === null) || factors.includes(null)) return null;
  return {
    symbol: v.symbol, date: v.date, grade: v.grade, score: v.score, basis: v.basis, rank: v.rank, count: v.count,
    nextUp: v.nextUp, fallBelow: v.fallBelow, monthAgo, direction: v.direction,
    factors: factors.filter((f) => f !== null),
    // Lists cached before the fields existed hold stored, unmarked grades only.
    strong: v.strong === true,
    preview: v.preview === true,
  };
}

/** Normalized grade list, or null for any other shape. */
function toStockGradeList(v: unknown): StockGradeList | null {
  if (!isRecord(v) || !Array.isArray(v.grades)) return null;
  const grades = v.grades.map(toStockGrade);
  return grades.includes(null) ? null : { grades: grades.filter((g) => g !== null) };
}

export function isStockGradeList(v: unknown): v is StockGradeList {
  return toStockGradeList(v) !== null;
}

/** GET /api/stocks/grades: newest stored grade of each tracked symbol; the server grades once a day. */
export async function getStockGrades(): Promise<StockGradeList> {
  const list = toStockGradeList(await readStocks('/grades'));
  if (list === null) throw new Error(BAD_SHAPE);
  return list;
}

/** GET /api/stocks/grades/history: one symbol's stored grades over six months, oldest first. */
export async function getStockGradeHistory(symbol: string): Promise<StockGradeHistory> {
  const body = await readStocks(`/grades/history?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || !Array.isArray(body.points)) throw new Error(BAD_SHAPE);
  const points = body.points.map(toGradePoint);
  if (points.includes(null)) throw new Error(BAD_SHAPE);
  return { symbol: body.symbol, points: points.filter((p) => p !== null) };
}

/** GET /api/stocks/grades/symbol: a tracked symbol's stored grade, or any other's computed on request. */
export async function getStockGrade(symbol: string): Promise<StockGradeOne> {
  const body = await readStocks(`/grades/symbol?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string') throw new Error(BAD_SHAPE);
  const grade = body.grade === null ? null : toStockGrade(body.grade);
  if (body.grade !== null && grade === null) throw new Error(BAD_SHAPE);
  return { symbol: body.symbol, grade };
}

const FUNDAMENTAL_FIELDS: readonly FundamentalField[] = [
  'price', 'shares', 'marketCap', 'eps', 'bps', 'dps', 'per', 'pbr', 'dividendYield', 'roe', 'foreignRate',
];
const FUNDAMENTAL_REASONS: readonly FundamentalReason[] = [
  'not-configured', 'not-covered', 'not-applicable', 'no-data', 'deficit', 'impaired', 'upstream',
];

/** A snapshot whose every figure is a number or null with a known reason; unknown reasons fail. */
function toFundamentalsSnapshot(v: unknown): FundamentalsSnapshot | null {
  if (!isRecord(v) || typeof v.date !== 'string' || !isCurrency(v.currency) || !isStrOrNull(v.period) ||
    typeof v.quoteSource !== 'string' || !isStrOrNull(v.statementSource) || !isStrOrNull(v.dividendSource) ||
    !isStrOrNull(v.incomeEnd) || !isRecord(v.missing)) return null;
  const missing: FundamentalsSnapshot['missing'] = {};
  const figures: Partial<Record<FundamentalField, number | null>> = {};
  for (const field of FUNDAMENTAL_FIELDS) {
    const value = v[field];
    const reason = v.missing[field];
    if (!isNumOrNull(value)) return null;
    if (value === null) {
      if (!FUNDAMENTAL_REASONS.includes(reason as FundamentalReason)) return null;
      missing[field] = reason as FundamentalReason;
    }
    figures[field] = value;
  }
  const num = (field: FundamentalField) => figures[field] ?? null;
  return {
    date: v.date,
    currency: v.currency,
    price: num('price'),
    shares: num('shares'),
    marketCap: num('marketCap'),
    eps: num('eps'),
    bps: num('bps'),
    dps: num('dps'),
    per: num('per'),
    pbr: num('pbr'),
    dividendYield: num('dividendYield'),
    roe: num('roe'),
    foreignRate: num('foreignRate'),
    period: v.period,
    quoteSource: v.quoteSource,
    statementSource: v.statementSource,
    dividendSource: v.dividendSource,
    incomeEnd: v.incomeEnd,
    missing,
  };
}

/** GET /api/stocks/fundamentals: the stored daily fundamentals of one symbol; never calls a source. */
export async function getStockFundamentals(symbol: string): Promise<StockFundamentals> {
  const body = await readStocks(`/fundamentals?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || !isCurrency(body.currency) ||
    typeof body.configured !== 'boolean' || typeof body.tracked !== 'boolean') throw new Error(BAD_SHAPE);
  const latest = body.latest === null ? null : toFundamentalsSnapshot(body.latest);
  if (body.latest !== null && latest === null) throw new Error(BAD_SHAPE);
  return { symbol: body.symbol, currency: body.currency, configured: body.configured, tracked: body.tracked, latest };
}

function isInstitutionFlows(v: unknown): v is InstitutionFlows {
  return isRecord(v) && isNum(v.pension) && isNum(v.financialInvestment) && isNum(v.trust) && isNum(v.privateEquity) &&
    isNum(v.insurance) && isNum(v.bank) && isNum(v.otherFinancial);
}

function isInvestorFlowWindow(v: unknown): v is InvestorFlowWindow {
  return isRecord(v) && Number.isInteger(v.days) && typeof v.from === 'string' && typeof v.to === 'string' &&
    isNum(v.individual) && isNum(v.foreign) && isNum(v.institution) && isNum(v.tradedValue) &&
    (v.institutions === null || isInstitutionFlows(v.institutions));
}

function isShortSaleWindow(v: unknown): v is ShortSaleWindow {
  return isRecord(v) && Number.isInteger(v.days) && typeof v.from === 'string' && typeof v.to === 'string' &&
    isNum(v.volume) && isNum(v.shortVolume) && isNumOrNull(v.share);
}

function isLendingBalance(v: unknown): v is LendingBalance {
  return isRecord(v) && typeof v.date === 'string' && isNum(v.balance) && isNumOrNull(v.value) &&
    isNumOrNull(v.change5d) && isNumOrNull(v.change20d);
}

function isMarginBalance(v: unknown): v is MarginBalance {
  return isRecord(v) && typeof v.date === 'string' && isNum(v.balance) && isNumOrNull(v.rate) &&
    isNumOrNull(v.change5d) && isNumOrNull(v.change20d);
}

function isShortPosition(v: unknown): v is ShortPosition {
  return isRecord(v) && typeof v.date === 'string' && isNum(v.balance) && isNumOrNull(v.value) && isNumOrNull(v.rate) &&
    isNumOrNull(v.change5d) && isNumOrNull(v.change20d);
}

function isForeignRate(v: unknown): v is ForeignRate {
  return isRecord(v) && typeof v.date === 'string' && isNum(v.rate);
}

/** GET /api/stocks/flows: the stored investor flows of one symbol over 5 and 20 trading days; never calls a source. */
export async function getStockFlows(symbol: string): Promise<StockFlows> {
  const body = await readStocks(`/flows?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || typeof body.configured !== 'boolean' ||
    typeof body.covered !== 'boolean' || typeof body.tracked !== 'boolean' || typeof body.creditConfigured !== 'boolean' ||
    !Array.isArray(body.investors) || !body.investors.every(isInvestorFlowWindow) ||
    !Array.isArray(body.shortSales) || !body.shortSales.every(isShortSaleWindow) ||
    !(body.lending === null || isLendingBalance(body.lending)) ||
    !(body.margin === null || isMarginBalance(body.margin)) ||
    !(body.shortPosition === null || isShortPosition(body.shortPosition)) ||
    !Array.isArray(body.foreignRates) || !body.foreignRates.every(isForeignRate)) throw new Error(BAD_SHAPE);
  return {
    symbol: body.symbol, configured: body.configured, covered: body.covered, tracked: body.tracked,
    creditConfigured: body.creditConfigured, investors: body.investors, shortSales: body.shortSales, lending: body.lending,
    margin: body.margin, shortPosition: body.shortPosition,
    foreignRates: body.foreignRates.map(({ date, rate }) => ({ date, rate })),
  };
}

function isPerHorizon<T>(v: unknown, is: (x: unknown) => x is T): v is PerHorizon<T> {
  return Array.isArray(v) && v.length === 3 && v.every(is);
}

const isCount = (v: unknown): v is number => Number.isInteger(v) && (v as number) >= 0;

function isBacktestStat(v: unknown): v is BacktestStat {
  return isRecord(v) && isNumOrNull(v.mean) && isNumOrNull(v.t) && isCount(v.n) && isNumOrNull(v.low) && isNumOrNull(v.high);
}

function isBacktestGrade(g: unknown, grade: number): boolean {
  return isRecord(g) && g.grade === grade && isPerHorizon(g.count, isCount) && isPerHorizon(g.mean, isNumOrNull) &&
    isPerHorizon(g.excess, isNumOrNull) && isPerHorizon(g.excessT, isNumOrNull) && isPerHorizon(g.hit, isNumOrNull);
}

/** True for a GradeBacktest answer: every grade, best first, the strong group and the statistics of each horizon. */
export function isGradeBacktest(v: unknown): v is GradeBacktest {
  return isRecord(v) && typeof v.from === 'string' && typeof v.to === 'string' && isCount(v.symbols) &&
    isCount(v.rebalances) && (v.basis === '' || v.basis === 'mixed' || isGradeBasis(v.basis)) &&
    Array.isArray(v.factors) && v.factors.every((f) => GRADE_FACTORS.includes(f as GradeFactorId)) &&
    isPerHorizon(v.horizons, isCount) && isRecord(v.hold) && isPerHorizon(v.hold.count, isCount) &&
    isPerHorizon(v.hold.mean, isNumOrNull) && Array.isArray(v.grades) && v.grades.length === 5 &&
    v.grades.every((g: unknown, i) => isBacktestGrade(g, 2 - i)) && isBacktestGrade(v.strong, 2) &&
    isPerHorizon(v.ic, isBacktestStat) && isPerHorizon(v.spread, isBacktestStat) && isPerHorizon(v.order, isNumOrNull) &&
    (v.verdict === 'ranked' || v.verdict === 'ends' || v.verdict === 'none' || v.verdict === 'insufficient');
}

/** GET /api/stocks/grades/backtest: walk-forward backtest of the account's grades on stored candles. */
export async function getGradeBacktest(): Promise<GradeBacktest> {
  const body = await readStocks('/grades/backtest');
  if (!isGradeBacktest(body)) throw new Error(BAD_SHAPE);
  return body;
}

/** Compared periods of GET /api/stocks/returns, in display order. */
export const STOCK_RETURN_PERIODS: readonly StockReturnPeriod[] = ['1d', '1w', '1m', '3m', '6m', '1y', 'ytd'];

function isStockPeriodReturn(v: unknown): v is StockPeriodReturn {
  return isRecord(v) && typeof v.from === 'string' && isNum(v.change);
}

function isStockReturns(v: unknown): v is StockReturns {
  if (!isRecord(v) || typeof v.symbol !== 'string' || !isStrOrNull(v.date) || !isNumOrNull(v.close)) return false;
  const returns = v.returns;
  return isRecord(returns) && STOCK_RETURN_PERIODS.every((id) => returns[id] === null || isStockPeriodReturn(returns[id]));
}

/** GET /api/stocks/returns: the watchlist's period returns on the stored daily closes, in watchlist order. */
export async function getStockReturns(): Promise<StockReturns[]> {
  const body = await readStocks('/returns');
  if (!Array.isArray(body) || !body.every(isStockReturns)) throw new Error(BAD_SHAPE);
  return body;
}

/** The selectable correlation windows, in display order. */
export const CORRELATION_WINDOWS: readonly CorrelationWindow[] = ['3m', '6m', '1y'];

function isCorrelationSymbol(v: unknown): v is CorrelationSymbol {
  return isRecord(v) && typeof v.symbol === 'string' && (v.prices === null || v.prices === 'yahoo' || v.prices === 'toss') &&
    isCount(v.returns);
}

function isSquare<T>(v: unknown, size: number, is: (x: unknown) => x is T): v is T[][] {
  return Array.isArray(v) && v.length === size && v.every((row) => Array.isArray(row) && row.length === size && row.every(is));
}

function isStockCorrelation(v: unknown): v is StockCorrelation {
  if (!isRecord(v) || !CORRELATION_WINDOWS.includes(v.window as CorrelationWindow) || !isStrOrNull(v.from) || !isStrOrNull(v.to) ||
    !isCount(v.minReturns) || !Array.isArray(v.symbols) || !v.symbols.every(isCorrelationSymbol) || !isStringArray(v.included)) {
    return false;
  }
  const size = v.symbols.length;
  return isSquare(v.matrix, size, isNumOrNull) && isSquare(v.counts, size, isCount) && isNumOrNull(v.meanCorrelation) &&
    isNumOrNull(v.effectiveCount) && isNumOrNull(v.effectiveBets) && isNumOrNull(v.firstFactor);
}

/** GET /api/stocks/correlation: the watchlist's return correlations and equal-weight diversification over window. */
export async function getStockCorrelation(window: CorrelationWindow): Promise<StockCorrelation> {
  const body = await readStocks(`/correlation?window=${window}`);
  if (!isStockCorrelation(body)) throw new Error(BAD_SHAPE);
  return body;
}

function isThesisClose(v: unknown): v is ThesisClose {
  return isRecord(v) && typeof v.date === 'string' && isNum(v.close);
}

function isStockThesis(v: unknown): v is StockThesis {
  return isRecord(v) && isNum(v.id) && typeof v.symbol === 'string' && typeof v.name === 'string' && isCurrency(v.currency) &&
    (v.direction === 'up' || v.direction === 'down') && isNum(v.startPrice) && typeof v.startDate === 'string' &&
    typeof v.startAt === 'string' && isNum(v.targetPrice) && typeof v.deadline === 'string' && typeof v.note === 'string' &&
    typeof v.createdAt === 'string' && typeof v.updatedAt === 'string' &&
    (v.status === 'open' || v.status === 'achieved' || v.status === 'expired' || v.status === 'canceled') &&
    isStrOrNull(v.resolvedDate) && isNumOrNull(v.resolvedPrice) && isStrOrNull(v.canceledAt) &&
    (v.latest === null || isThesisClose(v.latest));
}

/** Fixed messages of a refused thesis write; the server's text is never read. */
export const THESIS_WRITE_ERRORS: Readonly<Record<number, string>> = {
  400: '입력을 확인하세요. 상승 가설은 목표가가 지금 가격보다 높아야 하고 하락 가설은 낮아야 하며, 기한은 오늘 뒤 5년 안이어야 합니다. 메모는 2,000자까지입니다.',
  404: '가설이나 종목을 찾지 못했습니다.',
  502: '지금 가격을 가져오지 못해 가설을 저장하지 않았습니다.',
};

async function thesisRequest(path: string, init: RequestInit): Promise<StockThesis> {
  let response: Response;
  try {
    response = await stocksRequest(path, { ...init, headers: JSON_BODY_HEADERS });
  } catch (error) {
    const message = error instanceof ServerError ? THESIS_WRITE_ERRORS[error.status] : undefined;
    throw message === undefined ? error : new Error(message);
  }
  const body = await readJson(response);
  if (!isStockThesis(body)) throw new Error(BAD_SHAPE);
  return body;
}

/** GET /api/stocks/theses: the account's theses, newest first; `symbol` narrows them to one symbol. */
export async function getStockTheses(symbol?: string): Promise<StockThesis[]> {
  const body = await readStocks(symbol === undefined ? '/theses' : `/theses?symbol=${encodeURIComponent(symbol)}`);
  if (!Array.isArray(body) || !body.every(isStockThesis)) throw new Error(BAD_SHAPE);
  return body;
}

/** POST /api/stocks/theses: writes a thesis at the server's current quote of the symbol. */
export function createStockThesis(thesis: NewStockThesis): Promise<StockThesis> {
  return thesisRequest('/theses', { method: 'POST', body: JSON.stringify(thesis) });
}

/** PATCH /api/stocks/theses/{id}: replaces the note, the only part of a thesis that changes. */
export function editStockThesisNote(id: number, note: string): Promise<StockThesis> {
  return thesisRequest(`/theses/${id}`, { method: 'PATCH', body: JSON.stringify({ note }) });
}

/** POST /api/stocks/theses/{id}/cancel: ends an open thesis as canceled; it stays listed. */
export function cancelStockThesis(id: number): Promise<StockThesis> {
  return thesisRequest(`/theses/${id}/cancel`, { method: 'POST' });
}

function isThesisScore(v: unknown): v is ThesisScore {
  return isRecord(v) && isNum(v.judged) && isNum(v.achieved) && isNumOrNull(v.hitRate) && isNum(v.measured) &&
    isNumOrNull(v.meanReturn) && isNum(v.indexed) && isNumOrNull(v.meanIndex) && isNumOrNull(v.meanExcess) && isNum(v.beat);
}

function isThesisScoreGroups<K extends string>(v: unknown, keys?: readonly K[]): v is ThesisScoreGroup<K>[] {
  return Array.isArray(v) && v.every((g) => isRecord(g) && typeof g.key === 'string' &&
    (keys === undefined || (keys as readonly string[]).includes(g.key)) && isThesisScore(g));
}

const THESIS_TERMS: readonly ThesisTerm[] = ['1m', '3m', '6m', '1y', 'long'];

function isThesisScorecard(v: unknown): v is ThesisScorecard {
  return isRecord(v) && isThesisScore(v.total) && isThesisScore(v.recent) &&
    isThesisScoreGroups<ThesisDirection>(v.directions, ['up', 'down']) && isThesisScoreGroups(v.terms, THESIS_TERMS) &&
    isThesisScoreGroups(v.months) && isNum(v.open) && isNum(v.canceled);
}

/** GET /api/stocks/theses/scorecard: the account's judged theses summed up. */
export async function getThesisScorecard(): Promise<ThesisScorecard> {
  const body = await readStocks('/theses/scorecard');
  if (!isThesisScorecard(body)) throw new Error(BAD_SHAPE);
  return body;
}

function isPriceAlert(v: unknown): v is PriceAlert {
  return isRecord(v) && isNum(v.id) && typeof v.symbol === 'string' && typeof v.name === 'string' && isCurrency(v.currency) &&
    (v.direction === 'above' || v.direction === 'below') && isNum(v.price) && typeof v.createdAt === 'string' &&
    typeof v.armed === 'boolean' && isStrOrNull(v.firedAt) && isNumOrNull(v.firedPrice);
}

function isStockAlerts(v: unknown): v is StockAlerts {
  return isRecord(v) && typeof v.delivery === 'boolean' && isNum(v.thesisNear) && Array.isArray(v.alerts) &&
    v.alerts.every(isPriceAlert);
}

/** GET /api/stocks/alerts: the alert settings and price alerts; `symbol` narrows the alerts to one symbol. */
export async function getStockAlerts(symbol?: string): Promise<StockAlerts> {
  const body = await readStocks(symbol === undefined ? '/alerts' : `/alerts?symbol=${encodeURIComponent(symbol)}`);
  if (!isStockAlerts(body)) throw new Error(BAD_SHAPE);
  return body;
}

/** Fixed messages of a refused alert write; the server's text is never read. */
export const ALERT_WRITE_ERRORS: Readonly<Record<number, string>> = {
  400: '입력을 확인하세요. 알림 가격은 0보다 크고 지금 가격과 달라야 하며, 가격 알림은 50개까지입니다. 가설 근접 거리는 0~20%입니다.',
  404: '알림이나 종목을 찾지 못했습니다.',
  502: '지금 가격을 가져오지 못해 알림을 저장하지 않았습니다.',
};

async function alertRequest(path: string, init: RequestInit): Promise<Response> {
  try {
    return await stocksRequest(path, { ...init, headers: JSON_BODY_HEADERS });
  } catch (error) {
    const message = error instanceof ServerError ? ALERT_WRITE_ERRORS[error.status] : undefined;
    throw message === undefined ? error : new Error(message);
  }
}

/** POST /api/stocks/alerts: an alert at `price`; the server picks its direction from its current quote. */
export async function createPriceAlert(symbol: string, price: number): Promise<PriceAlert> {
  const body = await readJson(await alertRequest('/alerts', { method: 'POST', body: JSON.stringify({ symbol, price }) }));
  if (!isPriceAlert(body)) throw new Error(BAD_SHAPE);
  return body;
}

/** DELETE /api/stocks/alerts/{id}. */
export async function deletePriceAlert(id: number): Promise<void> {
  await alertRequest(`/alerts/${id}`, { method: 'DELETE' });
}

/** PUT /api/stocks/alerts/settings: how near an open thesis' target sends an alert, in percent (0 is off). */
export async function setThesisNear(thesisNear: number): Promise<void> {
  await alertRequest('/alerts/settings', { method: 'PUT', body: JSON.stringify({ thesisNear }) });
}

function isWeeklyBook(v: unknown): v is WeeklyBook {
  return isRecord(v) && typeof v.id === 'string' && isNumOrNull(v.return) && isNumOrNull(v.drawdown);
}

function isWeeklyCounts(v: unknown): v is WeeklyCount[] {
  return Array.isArray(v) && v.every((c) => isRecord(c) && typeof c.reason === 'string' && isNum(c.count));
}

function isWeeklyABBook(v: unknown): boolean {
  return isRecord(v) && isNum(v.return) && isNum(v.cagr) && isNum(v.maxDrawdown) && isNum(v.volatility) && isNum(v.sharpe) &&
    isNum(v.sortino) && isNum(v.calmar) && isNum(v.turnover);
}

const WEEKLY_DECISIONS: readonly string[] = ['adopt', 'keep', 'early', ''];

function isWeeklyAB(v: unknown): boolean {
  return isRecord(v) && typeof v.from === 'string' && typeof v.to === 'string' && isNum(v.days) && isNum(v.minDays) &&
    typeof v.enough === 'boolean' && isWeeklyABBook(v.a) && isWeeklyABBook(v.b) && isNum(v.returnGain) && isNum(v.sharpeGain) &&
    isNum(v.drawdownRise) && isNum(v.drawdownLimit) && typeof v.pass === 'boolean' && WEEKLY_DECISIONS.includes(v.decision as string);
}

function isWeeklyTrading(v: unknown): v is WeeklyTrading {
  return isRecord(v) && typeof v.running === 'boolean' && typeof v.mode === 'string' && Array.isArray(v.sleeves) &&
    v.sleeves.every(isWeeklyBook) && isWeeklyBook(v.account) && isNumOrNull(v.benchmark) && isNumOrNull(v.sp500) &&
    isWeeklyCounts(v.orders) && isWeeklyCounts(v.held) && isWeeklyCounts(v.rejected) && isWeeklyCounts(v.halts) &&
    (v.ab === null || isWeeklyAB(v.ab));
}

function isWeeklyMiss(v: unknown): v is WeeklyMiss {
  return isRecord(v) && typeof v.symbol === 'string' && typeof v.name === 'string' && isCurrency(v.currency) &&
    (v.direction === 'up' || v.direction === 'down') && isNum(v.start) && isNum(v.target) && typeof v.deadline === 'string' &&
    isStrOrNull(v.date) && isNumOrNull(v.close);
}

function isWeeklyTheses(v: unknown): v is WeeklyTheses {
  return isRecord(v) && isNum(v.achieved) && isNum(v.missed) && isNum(v.canceled) && Array.isArray(v.misses) &&
    v.misses.every(isWeeklyMiss) && isNum(v.judged) && isNumOrNull(v.hitRate);
}

function isWeeklyScheduleItems(v: unknown): v is WeeklyScheduleItem[] {
  return Array.isArray(v) && v.every((e) => isRecord(e) && typeof e.date === 'string' && isStrOrNull(e.time) &&
    (e.market === 'KR' || e.market === 'US') && typeof e.title === 'string' && isStrOrNull(e.symbol) && typeof e.estimated === 'boolean');
}

function isWeeklySchedule(v: unknown): v is WeeklySchedule {
  return isRecord(v) && typeof v.from === 'string' && typeof v.to === 'string' && isWeeklyScheduleItems(v.earnings) &&
    isWeeklyScheduleItems(v.indicators) && isWeeklyScheduleItems(v.closures) && isWeeklyScheduleItems(v.expiries) &&
    isWeeklyScheduleItems(v.rebalances) && isWeeklyScheduleItems(v.distributions);
}

const WEEKLY_AI_STATUSES: readonly WeeklyAI['status'][] = ['ok', 'off', 'over_budget', 'failed', 'rejected', 'pending'];

function isWeeklyAI(v: unknown): v is WeeklyAI {
  return isRecord(v) && WEEKLY_AI_STATUSES.includes(v.status as WeeklyAI['status']) && isStrOrNull(v.model) &&
    isStringArray(v.lines) && isNum(v.costKrw);
}

function isWeeklyReview(v: unknown): v is WeeklyReview {
  return isRecord(v) && typeof v.week === 'string' && typeof v.to === 'string' && (v.trading === null || isWeeklyTrading(v.trading)) &&
    isWeeklyTheses(v.theses) && isWeeklySchedule(v.schedule) && typeof v.createdAt === 'string' && typeof v.late === 'boolean' &&
    isStrOrNull(v.sentAt) && isWeeklyAI(v.ai);
}

/** Narrows GET /api/stocks/weekly-reviews. */
export function isWeeklyReviews(v: unknown): v is WeeklyReviews {
  return isRecord(v) && typeof v.on === 'boolean' && isStrOrNull(v.time) && typeof v.discord === 'boolean' && typeof v.ai === 'boolean' &&
    isNum(v.budgetKrw) && isNum(v.monthCostKrw) && Array.isArray(v.items) && v.items.every(isWeeklyReview);
}

/** GET /api/stocks/weekly-reviews: the weekly reviews, newest first, and whether this server makes them. */
export async function getWeeklyReviews(): Promise<WeeklyReviews> {
  const body = await readStocks('/weekly-reviews');
  if (!isWeeklyReviews(body)) throw new Error(BAD_SHAPE);
  return body;
}

/** GET /api/stocks/morning-summary: whether the Discord morning summary is on, at what time, and when it last went out. */
export async function getMorningSummaryStatus(): Promise<MorningSummaryStatus> {
  const body = await readStocks('/morning-summary');
  if (!isRecord(body) || typeof body.on !== 'boolean' || !isStrOrNull(body.time) || !isStrOrNull(body.sentAt)) throw new Error(BAD_SHAPE);
  return { on: body.on, time: body.time, sentAt: body.sentAt };
}
