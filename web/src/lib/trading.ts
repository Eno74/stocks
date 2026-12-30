// The auto-trading state and the owner's halt, resume, release of a stuck order and sales made in the app (/api/trading/*,
// docs/trading.md 6, 7, 8): the requests, what the panel says about them, and one in-memory copy of the
// status that the top bar's 긴급 정지 button, the market strip and the panel share. The status is not
// stored in the browser.
import { useEffect, useSyncExternalStore } from 'react';
import { BAD_SHAPE, JSON_BODY_HEADERS, JSON_HEADERS, readJson, request, ServerError } from './api.ts';
import { stockLabel } from './format.ts';
import { isNum, isRecord, isStrOrNull } from './guards.ts';
import type {
  TradingAccount,
  TradingActor,
  TradingCurvePoint,
  TradingExposure,
  TradingFills,
  TradingHalt,
  TradingHaltResult,
  TradingHandPart,
  TradingHandSymbol,
  TradingLog,
  TradingMode,
  TradingPerformance,
  TradingPoolWhy,
  TradingRelease,
  TradingReleaseOrder,
  TradingState,
  TradingStatus,
  TradingUniverse,
} from './model.ts';

const HALTS: readonly string[] = ['active', 'reducing', 'halted'];
const MODES: readonly string[] = ['off', 'paper', 'mock', 'live'];
const ACTORS: readonly string[] = ['web', 'discord', 'auto', ''];

function isTradingState(v: unknown): v is TradingState {
  return isRecord(v) && MODES.includes(v.mode as string) && HALTS.includes(v.halt as string) && typeof v.reason === 'string' &&
    isStrOrNull(v.changedAt) && ACTORS.includes(v.changedBy as string);
}

const isPendingOrder = (v: unknown) => isRecord(v) && typeof v.symbol === 'string' && ['buy', 'sell', ''].includes(v.side as string) &&
  isNum(v.shares) && typeof v.skip === 'string' && typeof v.outcome === 'string' && isStrOrNull(v.at);

const isOutlook = (v: unknown) => v === null || isRecord(v) && typeof v.at === 'string' && HALTS.includes(v.halt as string) &&
  Array.isArray(v.sleeves) && v.sleeves.every((s) => isRecord(s) && typeof s.id === 'string' && typeof s.strategy === 'string' &&
    typeof s.rest === 'string' && typeof s.waits === 'boolean' && isNum(s.leftover) && isStrOrNull(s.due) &&
    Array.isArray(s.orders) && s.orders.every(isPendingOrder));

const isStuckIntent = (v: unknown) => isRecord(v) && isNum(v.id) && typeof v.symbol === 'string' && typeof v.sleeve === 'string' &&
  (v.side === 'buy' || v.side === 'sell') && (v.currency === 'KRW' || v.currency === 'USD') && isNum(v.quantity) &&
  (v.limitPrice === null || isNum(v.limitPrice)) && typeof v.createdAt === 'string';

/** The fields of GET /api/trading/status the page reads; the money is the server's to check. */
export function isTradingStatus(v: unknown): v is TradingStatus {
  return isRecord(v) && isTradingState(v) && MODES.includes(v.engineMode as string) && typeof v.running === 'boolean' &&
    typeof v.reconciled === 'boolean' && typeof v.tradingDay === 'string' && isStrOrNull(v.quotesAt) &&
    isRecord(v.account) && typeof v.account.ordersToday === 'number' && isRecord(v.sp500) && Array.isArray(v.sp500.parts) &&
    (v.usdKrw === null || isNum(v.usdKrw)) && Array.isArray(v.stuckIntents) && v.stuckIntents.every(isStuckIntent) &&
    isOutlook(v.outlook) && isOutlook(v.trialOutlook);
}

export async function getTradingStatus(): Promise<TradingStatus> {
  const body = await readJson(await request('/api/trading/status', { headers: JSON_HEADERS }));
  if (!isTradingStatus(body)) throw new Error(BAD_SHAPE);
  return body;
}

const POINT_KINDS: readonly string[] = ['start', 'close', 'now'];

function isCurvePoints(v: unknown): v is TradingCurvePoint[] {
  return Array.isArray(v) && v.every((p) => isRecord(p) && typeof p.date === 'string' && POINT_KINDS.includes(p.kind as string) &&
    isNum(p.equity));
}

const isCurve = (v: unknown) => isRecord(v) && isNum(v.capital) && isCurvePoints(v.points);

const isBookRecord = (v: unknown, book: string) => isRecord(v) && v.book === book && HALTS.includes(v.halt as string) &&
  isNum(v.return) && isNum(v.cagr) && isNum(v.maxDrawdown) && isNum(v.volatility) && isNum(v.sharpe) && isNum(v.sortino) &&
  isNum(v.calmar) && isNum(v.turnover) && isNum(v.orders);

const DECISIONS: readonly string[] = ['adopt', 'keep', 'early'];

const isVerdict = (v: unknown) => isRecord(v) && isNum(v.returnGain) && isNum(v.sharpeGain) && isNum(v.drawdownRise) &&
  isNum(v.drawdownLimit) && typeof v.pass === 'boolean';

const isHeldRecord = (v: unknown) => isRecord(v) && typeof v.symbol === 'string' && isNum(v.return) && isNum(v.cagr) &&
  isNum(v.maxDrawdown) && isNum(v.volatility) && isNum(v.sharpe) && isNum(v.sortino) && isNum(v.calmar) && isVerdict(v.versusA) &&
  isVerdict(v.versusB);

const isComparison = (v: unknown) => isRecord(v) && typeof v.from === 'string' && typeof v.to === 'string' && isNum(v.days) &&
  isNum(v.minDays) && typeof v.enough === 'boolean' && typeof v.trial === 'string' && isBookRecord(v.a, 'A') && isBookRecord(v.b, 'B') &&
  (v.held === null || isHeldRecord(v.held)) && isVerdict(v.verdict) && DECISIONS.includes(v.decision as string) &&
  Array.isArray(v.curve) && v.curve.every((p) => isRecord(p) && typeof p.date === 'string' && isNum(p.a) && isNum(p.b) &&
    (p.held === null || isNum(p.held)));

const isBookPlan = (v: unknown) => isRecord(v) && isNum(v.round) && isStrOrNull(v.start) && typeof v.waiting === 'boolean' &&
  typeof v.compound === 'boolean' && isNum(v.drawdown) && isNum(v.dailyLoss) && Array.isArray(v.sleeves) &&
  v.sleeves.every((s) => isRecord(s) && typeof s.id === 'string' && typeof s.strategy === 'string' && isNum(s.weight) &&
    Array.isArray(s.symbols) && s.symbols.every((x) => typeof x === 'string') && typeof s.cash === 'string' && isNum(s.top) &&
    typeof s.filter === 'string' && isNum(s.maMonths) && isNum(s.installments));

/** The curves of GET /api/trading/performance; a curve's first point is its start. */
export function isTradingPerformance(v: unknown): v is TradingPerformance {
  return isRecord(v) && isStrOrNull(v.start) && (v.account === null || isCurve(v.account)) &&
    Array.isArray(v.sleeves) && v.sleeves.every((s) => isCurve(s) && typeof s.id === 'string') &&
    (v.benchmark === null || isRecord(v.benchmark) && typeof v.benchmark.symbol === 'string' && isCurvePoints(v.benchmark.points)) &&
    (v.comparison === null || isComparison(v.comparison)) && (v.trial === null || isBookPlan(v.trial)) &&
    isRecord(v.bar) && isNum(v.bar.minDays) && isNum(v.bar.drawdownRise);
}

export async function getTradingPerformance(): Promise<TradingPerformance> {
  const body = await readJson(await request('/api/trading/performance', { headers: JSON_HEADERS }));
  if (!isTradingPerformance(body)) throw new Error(BAD_SHAPE);
  return body;
}

/** The order log of the trading days from..to (YYYY-MM-DD, inclusive, at most 92 days). */
export async function getTradingLog(from: string, to: string): Promise<TradingLog> {
  const query = new URLSearchParams({ from, to });
  const body = await readJson(await request(`/api/trading/log?${query}`, { headers: JSON_HEADERS }));
  if (!isRecord(body) || typeof body.from !== 'string' || typeof body.to !== 'string' || !Array.isArray(body.intents) ||
    !Array.isArray(body.audit) || !Array.isArray(body.dividends) || !body.intents.every((i) => isRecord(i) && typeof i.id === 'number' &&
      (i.events === undefined || Array.isArray(i.events)))) {
    throw new Error(BAD_SHAPE);
  }
  return body as unknown as TradingLog;
}

const BOOKS: readonly string[] = ['A', 'B'];

const isFill = (v: unknown) => isRecord(v) && BOOKS.includes(v.book as string) && typeof v.date === 'string' &&
  typeof v.at === 'string' && isNum(v.quantity) && isNum(v.price) && isRecord(v.intent) && typeof v.intent.id === 'number' &&
  (v.intent.side === 'buy' || v.intent.side === 'sell') && (v.intent.currency === 'KRW' || v.intent.currency === 'USD') &&
  (v.intent.signal === undefined || isRecord(v.intent.signal) && (v.intent.signal.note === null || isRecord(v.intent.signal.note))) &&
  (v.review === null || isRecord(v.review) && typeof v.review.reason === 'string');

/** The fills of a symbol in paper books A and B (GET /api/trading/fills), the latest first. */
export async function getTradingFills(symbol: string): Promise<TradingFills> {
  const body = await readJson(await request(`/api/trading/fills?symbol=${encodeURIComponent(symbol)}`, { headers: JSON_HEADERS }));
  if (!isRecord(body) || typeof body.symbol !== 'string' || !Array.isArray(body.fills) || !body.fills.every(isFill)) {
    throw new Error(BAD_SHAPE);
  }
  return body as unknown as TradingFills;
}

const isUniverseWeek = (v: unknown) => v === null || isRecord(v) && typeof v.week === 'string' && typeof v.createdAt === 'string' &&
  isStrOrNull(v.reviewDue) && isStrOrNull(v.closedAt) && isRecord(v.reviews) && Array.isArray(v.picks) &&
  v.picks.every((p) => isRecord(p) && typeof p.symbol === 'string' && isNum(p.rank) && isNum(p.grade) && isNum(p.score) &&
    isNum(p.priceKrw) && isNum(p.turnoverKrw) && typeof p.picked === 'boolean');

/** The fields of GET /api/trading/universe the page reads. */
export function isTradingUniverse(v: unknown): v is TradingUniverse {
  return isRecord(v) && isRecord(v.rule) && isNum(v.rule.size) && isNum(v.rule.minTurnover) && isNum(v.rule.maxPrice) &&
    isNum(v.minGrade) && isNum(v.vetoDays) && typeof v.reviewer === 'boolean' && isUniverseWeek(v.latest) &&
    isUniverseWeek(v.effective) && Array.isArray(v.overrides) && Array.isArray(v.changes);
}

/**
 * GET /api/trading/universe: the rule's weekly pick of the stocks sleeve's candidates; null when no
 * stocks sleeve picks by rule on this server (503).
 */
export async function getTradingUniverse(): Promise<TradingUniverse | null> {
  let response: Response;
  try {
    response = await request('/api/trading/universe', { headers: JSON_HEADERS });
  } catch (err) {
    if (err instanceof ServerError && err.status === 503) return null;
    throw err;
  }
  const body = await readJson(response);
  if (!isTradingUniverse(body)) throw new Error(BAD_SHAPE);
  return body;
}

/**
 * PUT /api/trading/universe/overrides: always a candidate ('include'), never one ('exclude'), or back to
 * the rule ('clear'), with the owner's reason; the engine follows it within ten minutes. A refusal keeps
 * the server's reason.
 */
export async function setUniverseOverride(symbol: string, action: 'include' | 'exclude' | 'clear',
  reason: string): Promise<TradingUniverse> {
  const response = await request('/api/trading/universe/overrides',
    { method: 'PUT', headers: JSON_BODY_HEADERS, body: JSON.stringify({ symbol, action, reason }) }, true);
  const body = await readJson(response);
  if (!isTradingUniverse(body)) throw new Error(BAD_SHAPE);
  return body;
}

const isMoney = (v: unknown) => isRecord(v) && isNum(v.krw) && isNum(v.usd);

const isAccountPosition = (v: unknown) => isRecord(v) && typeof v.symbol === 'string' && typeof v.name === 'string' &&
  (v.market === 'KR' && v.currency === 'KRW' || v.market === 'US' && v.currency === 'USD') &&
  ['quantity', 'avgPrice', 'price', 'cost', 'value', 'pnl', 'pnlRate', 'dayPnl', 'dayRate'].every((k) => isNum(v[k]));

/** The fields of GET /api/trading/account the page reads. */
export function isTradingAccount(v: unknown): v is TradingAccount {
  return isRecord(v) && typeof v.at === 'string' && (v.usdkrw === null || isNum(v.usdkrw)) && Array.isArray(v.positions) &&
    v.positions.every(isAccountPosition) && isMoney(v.cost) && isMoney(v.value) && isMoney(v.pnl) && isMoney(v.dayPnl) &&
    isNum(v.pnlRate) && isNum(v.dayRate);
}

/**
 * A read of the owner's real Toss account, or why the server does not read it (503): 'keys' without the
 * Toss keys, 'account' when Toss's account list names no single brokerage account and TOSS_ACCOUNT_SEQ is
 * not set.
 */
export type TradingAccountRead = { account: TradingAccount } | { missing: 'keys' | 'account' };

/** GET /api/trading/account. A failed read of Toss (502) throws. */
export async function getTradingAccount(): Promise<TradingAccountRead> {
  let response: Response;
  try {
    response = await request('/api/trading/account', { headers: JSON_HEADERS }, true);
  } catch (err) {
    if (err instanceof ServerError && err.status === 503) {
      return { missing: err.reason?.startsWith('toss account not found') ? 'account' : 'keys' };
    }
    if (err instanceof ServerError && err.status === 502) throw new Error('토스에서 잔고를 읽지 못했습니다.');
    throw err;
  }
  const body = await readJson(response);
  if (!isTradingAccount(body)) throw new Error(BAD_SHAPE);
  return { account: body };
}

/** Why the rule did not pick a stock, in words. */
export const POOL_WHY_LABEL: Record<TradingPoolWhy, string> = {
  '': '선정', size: '순위 밖', price: '1주 가격 초과', turnover: '거래대금 부족', grade: '등급 미달', filing: '악재 공시',
  fund: '회사 아님(펀드)', 'no grade': '등급 없음', 'no bars': '일봉 부족', fx: '환율 없음',
};

async function changeHalt(path: string, sent: { reason: string; confirm?: true }): Promise<TradingHaltResult> {
  const response = await request(path, { method: 'POST', headers: JSON_BODY_HEADERS, body: JSON.stringify(sent) }, true);
  const body = await readJson(response);
  if (!isRecord(body) || typeof body.changed !== 'boolean' || !isTradingState(body.state)) throw new Error(BAD_SHAPE);
  return { changed: body.changed, state: body.state };
}

/** POST /api/trading/halt: halts (the default of the route); the reason may be empty. */
export function haltTrading(reason: string): Promise<TradingHaltResult> {
  return changeHalt('/api/trading/halt', { reason });
}

/**
 * POST /api/trading/resume: back to active. Sent only from the owner's confirmation on the page, with
 * the reason written there (the server refuses a resume without both), and after a passed reconciliation.
 */
export function resumeTrading(reason: string): Promise<TradingHaltResult> {
  return changeHalt('/api/trading/resume', { reason, confirm: true });
}

/**
 * POST /api/trading/release: ends a stuck order with what the owner read in the broker's app. Sent only
 * from the owner's confirmation, with the reason written there. The server compares it with the broker
 * first and refuses, in words for the owner, what does not match.
 */
export async function releaseOrder(intentId: number, outcome: TradingRelease, reason: string): Promise<{ short: boolean }> {
  const body = await readJson(await request('/api/trading/release',
    { method: 'POST', headers: JSON_BODY_HEADERS, body: JSON.stringify({ intentId, ...outcome, reason, confirm: true }) }, true));
  if (!isRecord(body) || !isRecord(body.intent) || body.intent.id !== intentId || typeof body.short !== 'boolean') throw new Error(BAD_SHAPE);
  return { short: body.short };
}

const isBrokerOrder = (v: unknown) => isRecord(v) && typeof v.id === 'string' && isStrOrNull(v.at) && isNum(v.quantity) &&
  isNum(v.filledQuantity) && isNum(v.avgPrice);

/** GET /api/trading/release: the broker's orders the stuck order may be, or is not, for the owner to name his own. */
export async function getReleaseOrders(intentId: number): Promise<TradingReleaseOrder[]> {
  const body = await readJson(await request(`/api/trading/release?intentId=${intentId}`, { headers: JSON_HEADERS }, true));
  if (!isRecord(body) || !Array.isArray(body.orders) ||
    !body.orders.every((o) => isBrokerOrder(o) && typeof o.maybe === 'boolean' && ['', 'quantity', 'price', 'bot'].includes(o.why))) {
    throw new Error(BAD_SHAPE);
  }
  return body.orders as TradingReleaseOrder[];
}

const isParts = (v: unknown) => Array.isArray(v) && v.every((p) => isRecord(p) && typeof p.sleeve === 'string' && isNum(p.quantity));

/** GET /api/trading/hand-sales: the symbols the broker holds fewer shares of than the ledger, read from the broker now. */
export async function getHandSales(): Promise<TradingHandSymbol[]> {
  const body = await readJson(await request('/api/trading/hand-sales', { headers: JSON_HEADERS }, true));
  if (!isRecord(body) || !Array.isArray(body.symbols) || !body.symbols.every((s) => isRecord(s) && typeof s.symbol === 'string' &&
    (s.currency === 'KRW' || s.currency === 'USD') && isNum(s.ledger) && isNum(s.broker) && isNum(s.short) && isNum(s.unexplained) &&
    isParts(s.sleeves) && typeof s.blocked === 'string' && Array.isArray(s.orders) &&
    s.orders.every((o) => isBrokerOrder(o) && isParts(o.sleeves)))) {
    throw new Error(BAD_SHAPE);
  }
  return body.symbols as TradingHandSymbol[];
}

/**
 * POST /api/trading/hand-sales: books a sale the owner made in the broker's app, as the list showed it. Sent only
 * from the owner's confirmation. The answer tells whether the engine counts as reconciled already.
 */
export async function bookHandSale(sale: { symbol: string; orderId: string; sleeves: TradingHandPart[]; fx?: number },
  reason: string): Promise<{ reconciled: boolean }> {
  const body = await readJson(await request('/api/trading/hand-sales',
    { method: 'POST', headers: JSON_BODY_HEADERS, body: JSON.stringify({ ...sale, reason, confirm: true }) }, true));
  if (!isRecord(body) || typeof body.reconciled !== 'boolean') throw new Error(BAD_SHAPE);
  return { reconciled: body.reconciled };
}

/** Why a halt, a resume or a comparison with the broker (a release, a sale made in the app) failed: the page's words and the server's own reason. */
export interface TradingFailure {
  message: string;
  reason: string | null;
}

export function tradingFailure(error: unknown, action: 'halt' | 'resume' | 'release' | 'hand'): TradingFailure {
  if (!(error instanceof ServerError)) {
    return { message: error instanceof Error ? error.message : '요청하지 못했습니다.', reason: null };
  }
  const { status, reason } = error;
  if (status === 400 && action === 'resume') return { message: '재개 사유를 적고 확인하세요.', reason };
  if (status === 403) return { message: '서버가 요청을 거절했습니다. 페이지를 새로 고친 뒤 다시 시도하세요.', reason };
  if (status === 409 && action === 'resume') {
    return { message: '엔진이 증권사(페이퍼 브로커)와 대사를 마쳐야 재개할 수 있습니다. 1분쯤 뒤 다시 시도하세요.', reason };
  }
  if (status === 503) return { message: '이 서버에서 자동투자가 꺼져 있습니다.', reason };
  // The server's words are for the owner here, and say what the broker shows.
  if ((action === 'release' || action === 'hand') && reason !== null && [400, 404, 409, 502].includes(status)) return { message: reason, reason: null };
  return { message: error.message, reason };
}

// ---- words ----

export const HALT_LABEL: Record<TradingHalt, string> = { active: '정상', reducing: '신규 매수 정지', halted: '정지' };
export const ACTOR_LABEL: Record<TradingActor, string> = { web: '웹', discord: '디스코드', auto: '자동' };

const TRIGGER_LABEL: Record<string, string> = {
  daily_loss: '일 손실 한도', daily_orders: '일 주문 수 상한', stale_quotes: '시세 오래됨', drawdown: '기간 손실 한도',
  reconcile_mismatch: '대사 불일치', oversold: '봇 보유보다 많이 팔림', unknown_order: '결과 모르는 주문', broker_errors: '증권사 오류 연속',
  token_revoked: '토큰 폐기 반복', clock_skew: '시계 어긋남', feed_down: '시세 연결 끊김', quote_stall: '시세 멈춤',
  price_jump: '가격 급변', price_invalid: '가격 이상(0원 이하)', fx_missing: '환율 누락', daily_stale: '일봉 수집 밀림',
  kr_circuit_breaker: '국내 서킷브레이커(지수 급락 추정)', us_circuit_breaker: '미국 서킷브레이커(SPY 급락 추정)',
  // The reasons of the state the server returned to when it lifted its own halt.
  daily_stale_cleared: '일봉 수집 회복(자동 해제)', stale_quotes_cleared: '시세 오래됨 해제(자동)',
};

/** "62.3%" of a fraction, '시세 없음' for null. */
function percent(v: number | null): string {
  return v === null ? '시세 없음' : `${(v * 100).toFixed(1)}%`;
}

/**
 * The account's S&P 500 exposure in words, each listing's part after it (its index named when it is
 * not the S&P 500 itself); null while the account holds none and has no capital. The chat's line
 * (internal/trading/chat.go sp500Line) says the same. Each listing is named by names when known.
 */
export function sp500Label(e: TradingExposure, names: ReadonlyMap<string, string>): string | null {
  if (e.weight === null && e.parts.length === 0) return null;
  const parts = e.parts.map((p) =>
    `${stockLabel(p.symbol, names.get(p.symbol))}${p.index === 'S&P 500' ? '' : ` ${p.index}`} ${percent(p.weight)}`);
  const total = e.weight === null ? percent(null) : `계좌의 ${percent(e.weight)}`;
  return parts.length === 0 ? total : `${total} (${parts.join(' · ')})`;
}

/** The reason of the saved state in words: an automatic halt's trigger named, the owner's words as written. */
export function reasonLabel(state: Pick<TradingState, 'changedBy' | 'reason'>): string {
  if (state.changedBy === 'auto') return TRIGGER_LABEL[state.reason] ?? state.reason;
  return state.reason;
}

const MODE_LABEL: Record<TradingMode, string> = { off: '꺼짐', paper: '페이퍼', mock: '모의', live: '실주문' };

/** What this server's engine may do: its mode, and for a live engine whether the owner allowed live orders. */
export function modeLabel(status: TradingStatus): string {
  if (!status.running) return '꺼짐';
  if (status.engineMode === 'live') return status.mode === 'live' ? '실주문' : '실주문 허용 전';
  if (status.engineMode === 'paper') return '페이퍼 · 실주문 잠김';
  return MODE_LABEL[status.engineMode];
}

/** modeLabel in a word or two, for the market strip. */
export function modeShort(status: TradingStatus): string {
  if (!status.running) return '꺼짐';
  if (status.engineMode === 'live' && status.mode !== 'live') return '실주문 대기';
  return MODE_LABEL[status.engineMode];
}

// ---- the shared status ----

export interface TradingView {
  status: TradingStatus | null;
  /** The last refresh's failure; the last good status stays. */
  error: string | null;
}

/** How often an open page reads the status again. */
const STATUS_PERIOD_MS = 60_000;

let view: TradingView = { status: null, error: null };
const listeners = new Set<() => void>();
let watchers = 0;
let timer: number | null = null;
let reading: Promise<void> | null = null;

function setView(next: TradingView): void {
  view = next;
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

/** Reads the status again (one read at a time). */
export function refreshTradingStatus(): Promise<void> {
  reading ??= getTradingStatus()
    .then((status) => setView({ status, error: null }), (error: unknown) =>
      setView({ ...view, error: error instanceof Error ? error.message : '상태를 읽지 못했습니다.' }))
    .finally(() => { reading = null; });
  return reading;
}

/** Puts the state a halt or a resume answered with into the status at once; a read follows. */
export function applyTradingState(state: TradingState): void {
  if (view.status !== null) setView({ ...view, status: { ...view.status, ...state } });
  void refreshTradingStatus();
}

/** Takes a released order off the stuck ones at once; a read follows. */
export function dropStuckIntent(id: number): void {
  if (view.status !== null) {
    setView({ ...view, status: { ...view.status, stuckIntents: view.status.stuckIntents.filter((i) => i.id !== id) } });
  }
  void refreshTradingStatus();
}

/** Forgets the status: a sign-out. */
export function clearTradingStatus(): void {
  setView({ status: null, error: null });
}

/** The shared status, read now and every minute while the page is visible and something shows it. */
export function useTradingStatus(): TradingView {
  useEffect(() => {
    watchers += 1;
    if (watchers === 1) {
      void refreshTradingStatus();
      timer = window.setInterval(() => { if (!document.hidden) void refreshTradingStatus(); }, STATUS_PERIOD_MS);
    }
    return () => {
      watchers -= 1;
      if (watchers === 0 && timer !== null) {
        window.clearInterval(timer);
        timer = null;
      }
    };
  }, []);
  return useSyncExternalStore(subscribe, () => view);
}

// ---- the panel ----

/** What the panel opens on: the halt's confirmation (긴급 정지), the resume form, or just the state. */
export type PanelFocus = 'halt' | 'resume' | null;
export type PanelRequest = { open: false } | { open: true; focus: PanelFocus };

let panel: PanelRequest = { open: false };
const panelListeners = new Set<() => void>();

function setPanel(next: PanelRequest): void {
  panel = next;
  for (const listener of panelListeners) listener();
}

export function openTradingPanel(focus: PanelFocus): void {
  setPanel({ open: true, focus });
}

export function closeTradingPanel(): void {
  setPanel({ open: false });
}

export function useTradingPanel(): PanelRequest {
  return useSyncExternalStore((listener) => {
    panelListeners.add(listener);
    return () => { panelListeners.delete(listener); };
  }, () => panel);
}
