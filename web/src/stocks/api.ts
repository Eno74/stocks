// Stocks requests (/api/stocks/...) on the shared request helpers of lib/api.ts. Errors carry only a
// fixed description; the response body is never read into an error or a log.
import { BAD_SHAPE, JSON_BODY_HEADERS, JSON_HEADERS, readJson, request, ServerError } from '../lib/api.ts';
import { isNum, isNumOrNull, isRecord, isStringArray, isStrOrNull } from '../lib/guards.ts';
import type {
  BacktestScale,
  BrokerConsensus,
  ConsensusChange,
  ConsensusSnapshot,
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
  InvestorFlowWindow,
  LendingBalance,
  ManualAccount,
  ManualTrade,
  ManualTradeInput,
  MarketIndex,
  MarketPoint,
  MarketSentiment,
  MarketSignalId,
  MarketWeather,
  MarketWeatherSignal,
  PerHorizon,
  Portfolio,
  PortfolioAccount,
  SentimentIndicator,
  SentimentIndicatorId,
  SentimentSource,
  SentimentSourceId,
  SentimentStatus,
  ShortSaleWindow,
  StockCandle,
  StockConsensus,
  StockEvent,
  StockEventList,
  StockEventSource,
  StockFlows,
  StockFundamentals,
  StockGrade,
  StockGradeHistory,
  StockGradeList,
  StockGradeOne,
  StockGradeValue,
  StockHolding,
  StockInterval,
  StockNewsItem,
  StockNewsList,
  StockOpinion,
  StockQuote,
  StockRule,
  StockRuleInput,
  StockRuleKind,
  StockSearchResult,
  StockTrade,
  StockTradeList,
} from './model.ts';

export const STOCKS_NOT_ALLOWED = '이 계정에서는 주식 기능을 쓸 수 없습니다.';
export const STOCKS_NOT_CONFIGURED = '토스증권 Open API가 서버에 설정되지 않았습니다.';
export const STOCKS_OVERSOLD = '그 날짜의 보유 수량보다 많이 파는 기록이 생깁니다.';
export const STOCK_RULE_EXISTS = '같은 종류·같은 대상의 규칙이 이미 있습니다.';

const STOCK_ERRORS: Readonly<Record<number, string>> = {
  403: STOCKS_NOT_ALLOWED,
  503: STOCKS_NOT_CONFIGURED,
  409: STOCKS_OVERSOLD,
};

const STOCK_RULE_ERRORS: Readonly<Record<number, string>> = { ...STOCK_ERRORS, 409: STOCK_RULE_EXISTS };

/** request() with the stock-specific statuses turned into fixed messages; the body is never read. */
async function stocksRequest(path: string, init: RequestInit, errors = STOCK_ERRORS): Promise<Response> {
  try {
    return await request(`/api/stocks${path}`, init);
  } catch (error) {
    const message = error instanceof ServerError ? errors[error.status] : undefined;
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

function isBroker(value: unknown): value is 'manual' {
  return value === 'manual';
}

function isSide(value: unknown): value is 'buy' | 'sell' {
  return value === 'buy' || value === 'sell';
}

function isStockQuote(v: unknown): v is StockQuote {
  return isRecord(v) && typeof v.symbol === 'string' && typeof v.name === 'string' && typeof v.market === 'string' &&
    isCurrency(v.currency) && isNum(v.price) && isNumOrNull(v.previousClose) && isNumOrNull(v.change) &&
    isNumOrNull(v.changeRate) && isStrOrNull(v.at);
}

function isStockCandle(v: unknown): v is StockCandle {
  return isRecord(v) && typeof v.date === 'string' && isNum(v.open) && isNum(v.high) && isNum(v.low) &&
    isNum(v.close) && isNum(v.volume);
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

function isStockHolding(v: unknown): v is StockHolding {
  return isRecord(v) && typeof v.symbol === 'string' && typeof v.name === 'string' && isCurrency(v.currency) &&
    isNum(v.quantity) && isNum(v.averagePrice) && isNumOrNull(v.price) && isNumOrNull(v.marketValue) &&
    isNumOrNull(v.profitLoss) && isNumOrNull(v.profitRate);
}

function isPortfolioAccount(v: unknown): v is PortfolioAccount {
  return isRecord(v) && typeof v.id === 'string' && isBroker(v.broker) && typeof v.name === 'string' &&
    Array.isArray(v.holdings) && v.holdings.every(isStockHolding);
}

/** Also rejects cached portfolios from before account linking was withdrawn that hold broker accounts. */
export function isPortfolio(v: unknown): v is Portfolio {
  return isRecord(v) && isNumOrNull(v.usdKrw) && Array.isArray(v.accounts) && v.accounts.every(isPortfolioAccount);
}

function isStockTrade(v: unknown): v is StockTrade {
  return isRecord(v) && typeof v.id === 'string' && typeof v.accountId === 'string' && isBroker(v.broker) &&
    typeof v.date === 'string' && typeof v.symbol === 'string' && typeof v.name === 'string' && isSide(v.side) &&
    isNum(v.quantity) && isNumOrNull(v.price) && isNumOrNull(v.amount) && isNumOrNull(v.fee) &&
    isCurrency(v.currency);
}

function isManualAccount(v: unknown): v is ManualAccount {
  return isRecord(v) && Number.isInteger(v.id) && typeof v.name === 'string';
}

function isManualTrade(v: unknown): v is ManualTrade {
  return isRecord(v) && Number.isInteger(v.id) && Number.isInteger(v.accountId) && typeof v.date === 'string' &&
    typeof v.symbol === 'string' && isSide(v.side) && isNum(v.quantity) && isNum(v.price) && isNum(v.fee);
}

function toQuote(q: StockQuote): StockQuote {
  const { symbol, name, market, currency, price, previousClose, change, changeRate, at } = q;
  return { symbol, name, market, currency, price, previousClose, change, changeRate, at };
}

function toHolding(h: StockHolding): StockHolding {
  const { symbol, name, currency, quantity, averagePrice, price, marketValue, profitLoss, profitRate } = h;
  return { symbol, name, currency, quantity, averagePrice, price, marketValue, profitLoss, profitRate };
}

function toManualAccount({ id, name }: ManualAccount): ManualAccount {
  return { id, name };
}

function toManualTrade(t: ManualTrade): ManualTrade {
  const { id, accountId, date, symbol, side, quantity, price, fee } = t;
  return { id, accountId, date, symbol, side, quantity, price, fee };
}

async function readManualAccount(response: Response): Promise<ManualAccount> {
  const body = await readJson(response);
  if (!isManualAccount(body)) throw new Error(BAD_SHAPE);
  return toManualAccount(body);
}

async function readManualTrade(response: Response): Promise<ManualTrade> {
  const body = await readJson(response);
  if (!isManualTrade(body)) throw new Error(BAD_SHAPE);
  return toManualTrade(body);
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

export async function getStockCandles(symbol: string, interval: StockInterval): Promise<StockCandle[]> {
  const body = await readStocks(
    `/candles?symbol=${encodeURIComponent(symbol)}&interval=${encodeURIComponent(interval)}`,
  );
  if (!Array.isArray(body) || !body.every(isStockCandle)) throw new Error(BAD_SHAPE);
  return body.map(({ date, open, high, low, close, volume }) => ({ date, open, high, low, close, volume }));
}

export async function getMarketIndices(): Promise<MarketIndex[]> {
  const body = await readStocks('/indices');
  if (!isMarketIndexList(body)) throw new Error(BAD_SHAPE);
  return body.map(({ code, name, value, change, changeRate, at, error, history }) =>
    ({ code, name, value, change, changeRate, at, error, history: history.map(({ date, close }) => ({ date, close })) }));
}

export async function getPortfolio(): Promise<Portfolio> {
  const body = await readStocks('/portfolio');
  if (!isPortfolio(body)) throw new Error(BAD_SHAPE);
  return {
    usdKrw: body.usdKrw,
    accounts: body.accounts.map(({ id, broker, name, holdings }) => ({ id, broker, name, holdings: holdings.map(toHolding) })),
  };
}

/** Also rejects cached trade lists from before account linking was withdrawn that hold broker fills. */
export function isStockTradeList(v: unknown): v is StockTradeList {
  return isRecord(v) && Array.isArray(v.trades) && v.trades.every(isStockTrade);
}

export async function getStockTrades(): Promise<StockTradeList> {
  const body = await readStocks('/trades');
  if (!isStockTradeList(body)) throw new Error(BAD_SHAPE);
  return {
    trades: body.trades.map(({ id, accountId, broker, date, symbol, name, side, quantity, price, amount, fee, currency }) =>
      ({ id, accountId, broker, date, symbol, name, side, quantity, price, amount, fee, currency })),
  };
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

/** GET /api/stocks/events: earnings, dividend and lock-up dates of the watchlist and holdings. */
export async function getStockEvents(): Promise<StockEventList> {
  const body = await readStocks('/events');
  if (!isStockEventList(body)) throw new Error(BAD_SHAPE);
  return {
    events: body.events.map(({ symbol, name, kind, date, estimated, timing, amount, exDate, shares, source }) =>
      ({ symbol, name, kind, date, estimated, timing, amount, exDate, shares, source })),
    sources: body.sources.map(({ id, status, updatedAt }) => ({ id, status, updatedAt })),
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
  return Number.isInteger(v) && (v as number) >= -3 && (v as number) <= 3;
}

function isGradeBasis(v: unknown): v is GradeBasis {
  return v === 'peers' || v === 'history' || v === 'universe';
}

function toGradePoint(v: unknown): GradePoint | null {
  return isRecord(v) && typeof v.date === 'string' && isGradeValue(v.grade) ? { date: v.date, grade: v.grade } : null;
}

const GRADE_STATUSES: readonly GradeFactor['status'][] = ['ok', 'accumulating', 'no-data', 'no-source'];

/** A grade factor; `remaining` and `waitFor` are absent from grades cached before the accumulating status. */
function toGradeFactor(v: unknown, id: GradeFactorId): GradeFactor | null {
  if (!isRecord(v) || v.id !== id || !GRADE_STATUSES.includes(v.status as GradeFactor['status']) ||
    !isNumOrNull(v.percentile) || !(v.basis === null || isGradeBasis(v.basis)) || !isRecord(v.metrics) ||
    (v.status === 'ok') !== (v.percentile !== null && v.basis !== null)) return null;
  const remaining = v.remaining ?? null;
  const waitFor = v.waitFor ?? null;
  if (!isNumOrNull(remaining) || !(waitFor === null || waitFor === 'history' || waitFor === 'input') ||
    (v.status === 'accumulating') !== (remaining !== null && waitFor !== null)) return null;
  const metrics: GradeFactor['metrics'] = {};
  for (const [name, value] of Object.entries(v.metrics)) {
    if (!GRADE_METRICS.includes(name as GradeMetric) || !isNum(value)) return null;
    metrics[name as GradeMetric] = value;
  }
  return { id, status: v.status as GradeFactor['status'], percentile: v.percentile, basis: v.basis, metrics, remaining, waitFor };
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
    // Lists cached before the field existed hold stored grades only.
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
    typeof v.quoteSource !== 'string' || !isStrOrNull(v.statementSource) || !isRecord(v.missing)) return null;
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

function isInvestorFlowWindow(v: unknown): v is InvestorFlowWindow {
  return isRecord(v) && Number.isInteger(v.days) && typeof v.from === 'string' && typeof v.to === 'string' &&
    isNum(v.individual) && isNum(v.foreign) && isNum(v.institution) && isNum(v.tradedValue);
}

function isShortSaleWindow(v: unknown): v is ShortSaleWindow {
  return isRecord(v) && Number.isInteger(v.days) && typeof v.from === 'string' && typeof v.to === 'string' &&
    isNum(v.volume) && isNum(v.shortVolume) && isNumOrNull(v.share);
}

function isLendingBalance(v: unknown): v is LendingBalance {
  return isRecord(v) && typeof v.date === 'string' && isNum(v.balance) && isNumOrNull(v.value) &&
    isNumOrNull(v.change5d) && isNumOrNull(v.change20d);
}

/** GET /api/stocks/flows: the stored investor flows of one symbol over 5 and 20 trading days; never calls a source. */
export async function getStockFlows(symbol: string): Promise<StockFlows> {
  const body = await readStocks(`/flows?symbol=${encodeURIComponent(symbol)}`);
  if (!isRecord(body) || typeof body.symbol !== 'string' || typeof body.configured !== 'boolean' ||
    typeof body.covered !== 'boolean' || typeof body.tracked !== 'boolean' ||
    !Array.isArray(body.investors) || !body.investors.every(isInvestorFlowWindow) ||
    !Array.isArray(body.shortSales) || !body.shortSales.every(isShortSaleWindow) ||
    !(body.lending === null || isLendingBalance(body.lending))) throw new Error(BAD_SHAPE);
  return {
    symbol: body.symbol, configured: body.configured, covered: body.covered, tracked: body.tracked,
    investors: body.investors, shortSales: body.shortSales, lending: body.lending,
  };
}

function isPerHorizon<T>(v: unknown, is: (x: unknown) => x is T): v is PerHorizon<T> {
  return Array.isArray(v) && v.length === 3 && v.every(is);
}

const isCount = (v: unknown): v is number => Number.isInteger(v) && (v as number) >= 0;
const isBoolOrNull = (v: unknown): v is boolean | null => v === null || typeof v === 'boolean';

function isBacktestScale(v: unknown, steps: 7 | 5): v is BacktestScale {
  const top = (steps - 1) / 2;
  return isRecord(v) && v.steps === steps && Array.isArray(v.grades) && v.grades.length === steps &&
    v.grades.every((g: unknown, i) => isRecord(g) && g.grade === top - i && isPerHorizon(g.count, isCount) &&
      isPerHorizon(g.mean, isNumOrNull) && isPerHorizon(g.excess, isNumOrNull) && isPerHorizon(g.hit, isNumOrNull)) &&
    isPerHorizon(v.ordered, isBoolOrNull) && isPerHorizon(v.spread, isNumOrNull);
}

/** True for a GradeBacktest answer: both scales with every grade, best first. */
export function isGradeBacktest(v: unknown): v is GradeBacktest {
  return isRecord(v) && typeof v.from === 'string' && typeof v.to === 'string' && isCount(v.symbols) &&
    isCount(v.rebalances) && (v.basis === '' || v.basis === 'mixed' || isGradeBasis(v.basis)) &&
    Array.isArray(v.factors) && v.factors.every((f) => GRADE_FACTORS.includes(f as GradeFactorId)) &&
    isPerHorizon(v.horizons, isCount) && isRecord(v.hold) && isPerHorizon(v.hold.count, isCount) &&
    isPerHorizon(v.hold.mean, isNumOrNull) && Array.isArray(v.scales) && v.scales.length === 2 &&
    isBacktestScale(v.scales[0], 7) && isBacktestScale(v.scales[1], 5) &&
    (v.recommended === 'seven' || v.recommended === 'five' || v.recommended === 'none' || v.recommended === 'insufficient');
}

/** GET /api/stocks/grades/backtest: walk-forward backtest of the account's grades on stored candles. */
export async function getGradeBacktest(): Promise<GradeBacktest> {
  const body = await readStocks('/grades/backtest');
  if (!isGradeBacktest(body)) throw new Error(BAD_SHAPE);
  return body;
}

export async function getStockAccounts(): Promise<ManualAccount[]> {
  const body = await readStocks('/accounts');
  if (!Array.isArray(body) || !body.every(isManualAccount)) throw new Error(BAD_SHAPE);
  return body.map(toManualAccount);
}

export async function createStockAccount(name: string): Promise<ManualAccount> {
  return readManualAccount(await stocksRequest('/accounts', {
    method: 'POST', headers: JSON_BODY_HEADERS, body: JSON.stringify({ name }),
  }));
}

export async function renameStockAccount(id: number, name: string): Promise<ManualAccount> {
  return readManualAccount(await stocksRequest(`/accounts/${encodeURIComponent(String(id))}`, {
    method: 'PATCH', headers: JSON_BODY_HEADERS, body: JSON.stringify({ name }),
  }));
}

export async function deleteStockAccount(id: number): Promise<void> {
  await stocksRequest(`/accounts/${encodeURIComponent(String(id))}`, { method: 'DELETE' });
}

export async function createManualTrade(input: ManualTradeInput): Promise<ManualTrade> {
  return readManualTrade(await stocksRequest('/manual-trades', {
    method: 'POST', headers: JSON_BODY_HEADERS, body: JSON.stringify(input),
  }));
}

export async function updateManualTrade(id: number, input: ManualTradeInput): Promise<ManualTrade> {
  return readManualTrade(await stocksRequest(`/manual-trades/${encodeURIComponent(String(id))}`, {
    method: 'PATCH', headers: JSON_BODY_HEADERS, body: JSON.stringify(input),
  }));
}

export async function deleteManualTrade(id: number): Promise<void> {
  await stocksRequest(`/manual-trades/${encodeURIComponent(String(id))}`, { method: 'DELETE' });
}

const STOCK_RULE_KINDS: readonly StockRuleKind[] = ['stopLoss', 'weightCap', 'earningsBlackout', 'cashFloor'];

function isStockRule(v: unknown): v is StockRule {
  return isRecord(v) && isNum(v.id) && STOCK_RULE_KINDS.includes(v.kind as StockRuleKind) && isStrOrNull(v.symbol) &&
    isNum(v.value) && isNumOrNull(v.cash);
}

/** Also rejects stored rule lists of another shape. */
export function isStockRuleList(v: unknown): v is StockRule[] {
  return Array.isArray(v) && v.every(isStockRule);
}

function toStockRule({ id, kind, symbol, value, cash }: StockRule): StockRule {
  return { id, kind, symbol, value, cash };
}

async function readStockRule(response: Response): Promise<StockRule> {
  const body = await readJson(response);
  if (!isStockRule(body)) throw new Error(BAD_SHAPE);
  return toStockRule(body);
}

/** GET /api/stocks/rules: the account's rules in creation order. */
export async function getStockRules(): Promise<StockRule[]> {
  const body = await readStocks('/rules');
  if (!isStockRuleList(body)) throw new Error(BAD_SHAPE);
  return body.map(toStockRule);
}

export async function createStockRule(input: StockRuleInput): Promise<StockRule> {
  return readStockRule(await stocksRequest('/rules', {
    method: 'POST', headers: JSON_BODY_HEADERS, body: JSON.stringify(input),
  }, STOCK_RULE_ERRORS));
}

export async function updateStockRule(id: number, input: StockRuleInput): Promise<StockRule> {
  return readStockRule(await stocksRequest(`/rules/${encodeURIComponent(String(id))}`, {
    method: 'PATCH', headers: JSON_BODY_HEADERS, body: JSON.stringify(input),
  }, STOCK_RULE_ERRORS));
}

export async function deleteStockRule(id: number): Promise<void> {
  await stocksRequest(`/rules/${encodeURIComponent(String(id))}`, { method: 'DELETE' }, STOCK_RULE_ERRORS);
}