// Live prices of the symbols on screen: one EventSource per tab (GET /api/stocks/live) for the union of
// what every mounted widget and stocks view asks for. Ticks stay in memory only, since they change
// several times a second; the cached REST quotes remain the fallback and carry the previous close.
import { useEffect, useSyncExternalStore } from 'react';
import { stockLiveUrl, toLiveStatus, toLiveTicks } from './api.ts';
import type { LiveMode, LiveStatus, LiveTick, StockCandle, StockQuote } from './model.ts';
import { marketOf } from './stocks.ts';

/** The server streams at most 100 symbols per connection. */
const MAX_SYMBOLS = 100;
/** Mounting views ask one after another; the stream reopens once they settle. */
const SETTLE_MS = 200;
const RETRY_MIN_MS = 5_000;
const RETRY_MAX_MS = 60_000;
/** A streamed symbol without a trade for this long is shown as quiet, not 실시간. */
export const LIVE_FRESH_MS = 90_000;
/** Trades kept per symbol for the 체결 card, newest first. */
export const TRADE_ROWS = 30;

/** A kept tick and its place in the symbol's list, counting up from the first one kept. */
export interface LiveTrade extends LiveTick {
  seq: number;
}

export interface LiveState {
  ticks: ReadonlyMap<string, LiveTick>;
  /** Each streamed symbol's ticks since this page opened it, newest first, at most TRADE_ROWS. */
  trades: ReadonlyMap<string, readonly LiveTrade[]>;
  status: LiveStatus | null;
}

const wanted = new Map<string, number>();
const listeners = new Set<() => void>();
let state: LiveState = { ticks: new Map(), trades: new Map(), status: null };
let source: EventSource | null = null;
let sourceKey = '';
let settleTimer: number | undefined;
let retryTimer: number | undefined;
let retryMs = RETRY_MIN_MS;
let watchingVisibility = false;

function emit(next: LiveState): void {
  state = next;
  for (const listener of listeners) listener();
}

function close(): void {
  source?.close();
  source = null;
  sourceKey = '';
  window.clearTimeout(retryTimer);
  retryTimer = undefined;
}

function open(symbols: readonly string[], key: string): void {
  const es = new EventSource(stockLiveUrl(symbols));
  source = es;
  sourceKey = key;
  es.addEventListener('open', () => {
    retryMs = RETRY_MIN_MS;
  });
  es.addEventListener('status', (event) => {
    const status = toLiveStatus((event as MessageEvent<string>).data);
    if (status !== null && source === es) emit({ ...state, status });
  });
  es.addEventListener('ticks', (event) => {
    const ticks = toLiveTicks((event as MessageEvent<string>).data);
    if (ticks === null || ticks.length === 0 || source !== es) return;
    const next = new Map(state.ticks);
    const trades = new Map(state.trades);
    for (const tick of ticks) {
      next.set(tick.symbol, tick);
      trades.set(tick.symbol, withTrade(trades.get(tick.symbol) ?? [], tick, TRADE_ROWS));
    }
    emit({ ...state, ticks: next, trades });
  });
  es.addEventListener('error', () => {
    // EventSource retries a dropped connection itself; an HTTP error (a restart behind the tunnel,
    // a signed-out session) closes it for good, so it is reopened later with a growing wait.
    if (es.readyState !== EventSource.CLOSED || source !== es) return;
    source = null;
    sourceKey = '';
    if (state.status !== null) emit({ ...state, status: null });
    retryTimer = window.setTimeout(() => {
      retryTimer = undefined;
      sync();
    }, retryMs);
    retryMs = Math.min(retryMs * 2, RETRY_MAX_MS);
  });
}

/** Opens, reopens or closes the stream for the wanted symbols; a hidden tab streams nothing. */
function sync(): void {
  const symbols = [...wanted.keys()].sort().slice(0, MAX_SYMBOLS);
  const key = symbols.join(',');
  if (typeof EventSource === 'undefined' || document.hidden || key === '') {
    close();
    if (state.status !== null) emit({ ...state, status: null });
    return;
  }
  if (key === sourceKey || retryTimer !== undefined) return;
  close();
  open(symbols, key);
}

function scheduleSync(): void {
  window.clearTimeout(settleTimer);
  settleTimer = window.setTimeout(sync, SETTLE_MS);
}

/** Streams symbols until the returned function is called. */
export function watchLive(symbols: readonly string[]): () => void {
  if (!watchingVisibility && typeof document !== 'undefined') {
    watchingVisibility = true;
    document.addEventListener('visibilitychange', sync);
  }
  for (const symbol of symbols) wanted.set(symbol, (wanted.get(symbol) ?? 0) + 1);
  scheduleSync();
  return () => {
    let forgot = false;
    for (const symbol of symbols) {
      const n = (wanted.get(symbol) ?? 0) - 1;
      if (n > 0) {
        wanted.set(symbol, n);
      } else {
        wanted.delete(symbol);
        forgot = state.trades.has(symbol) || forgot;
      }
    }
    // A symbol nobody shows any more starts its trade list afresh when it comes back.
    if (forgot) emit({ ...state, trades: new Map([...state.trades].filter(([symbol]) => wanted.has(symbol))) });
    scheduleSync();
  };
}

/** Keeps symbols in this tab's stream while the component is mounted. */
export function useLiveSymbols(symbols: readonly string[]): void {
  const key = symbols.join(',');
  useEffect(() => (key === '' ? undefined : watchLive(key.split(','))), [key]);
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** The newest ticks and stream status; re-renders on every server batch (at most twice a second). */
export function useLive(): LiveState {
  return useSyncExternalStore(subscribe, () => state, () => state);
}

const DATE_FORMATS = {
  KR: new Intl.DateTimeFormat('en-CA', { timeZone: 'Asia/Seoul', year: 'numeric', month: '2-digit', day: '2-digit' }),
  US: new Intl.DateTimeFormat('en-CA', { timeZone: 'America/New_York', year: 'numeric', month: '2-digit', day: '2-digit' }),
} as const;

/** Trading date (YYYY-MM-DD) of a time: the Seoul date, or for US symbols the New York date of 4 hours later. */
export function tradingDateOf(symbol: string, epochMs: number): string {
  const market = marketOf(symbol);
  return DATE_FORMATS[market].format(new Date(market === 'US' ? epochMs + 4 * 3_600_000 : epochMs));
}

/**
 * The quote with a newer tick's price. The change is against the quote's previous close, so a tick
 * of a later trading date (the quote is yesterday's) leaves the change unknown until the quote refreshes.
 */
export function withLiveTick(quote: StockQuote, tick: LiveTick | undefined): StockQuote {
  if (tick === undefined || tick.symbol !== quote.symbol) return quote;
  const tickMs = Date.parse(tick.at);
  const quoteMs = quote.at === null ? Number.NaN : Date.parse(quote.at);
  if (Number.isFinite(quoteMs) && tickMs <= quoteMs) return quote;
  const sameDate = Number.isFinite(quoteMs) && tradingDateOf(quote.symbol, tickMs) === tradingDateOf(quote.symbol, quoteMs);
  const prev = sameDate ? quote.previousClose : null;
  const change = prev === null ? null : tick.price - prev;
  const changeRate = prev === null || change === null || prev === 0 ? null : (change / prev) * 100;
  return { ...quote, price: tick.price, change, changeRate, at: tick.at };
}

/**
 * Minute candles with a tick folded into the last one, or a new last candle when the tick opens the
 * next bar of the same trading date. Volume stays the server's: the stream may drop trades.
 */
export function withLiveCandle(candles: readonly StockCandle[], tick: LiveTick | undefined, minutes: number, symbol: string): readonly StockCandle[] {
  const last = candles[candles.length - 1];
  if (tick === undefined || tick.symbol !== symbol || last?.at === undefined) return candles;
  const lastMs = Date.parse(last.at);
  const tickMs = Date.parse(tick.at);
  if (!(tickMs >= lastMs)) return candles;
  const size = minutes * 60_000;
  const start = Math.floor(tickMs / size) * size;
  if (start === lastMs) {
    const merged = { ...last, high: Math.max(last.high, tick.price), low: Math.min(last.low, tick.price), close: tick.price };
    return [...candles.slice(0, -1), merged];
  }
  if (start < lastMs + size || tradingDateOf(symbol, tickMs) !== last.date) return candles;
  const p = tick.price;
  return [...candles, { date: last.date, at: new Date(start).toISOString(), open: p, high: p, low: p, close: p, volume: 0 }];
}

/**
 * A symbol's trade list (newest first) with tick in front, at most `limit` long. A tick older than the
 * newest one kept, or the same trade again (a reconnect resends the latest), leaves the list as it is.
 */
export function withTrade(list: readonly LiveTrade[], tick: LiveTick, limit: number): readonly LiveTrade[] {
  const newest = list[0];
  if (newest !== undefined) {
    const gap = Date.parse(tick.at) - Date.parse(newest.at);
    if (gap < 0 || (gap === 0 && tick.price === newest.price && tick.volume === newest.volume)) return list;
  }
  return [{ ...tick, seq: (newest?.seq ?? 0) + 1 }, ...list.slice(0, limit - 1)];
}

/** Short label of how a symbol's price is updated; null when there is nothing to tell. */
export function liveLabel(mode: LiveMode | undefined, tick: LiveTick | undefined, delaySeconds: number | undefined, now: number): string | null {
  switch (mode) {
    case 'live':
      return tick !== undefined && now - Date.parse(tick.at) < LIVE_FRESH_MS ? '실시간' : null;
    case 'delayed':
      return delaySeconds === undefined || delaySeconds < 90 ? '지연' : `${Math.round(delaySeconds / 60)}분 지연`;
    case 'poll':
      return '10초 간격';
    default:
      return null;
  }
}

/** The label of symbol in state, with the delay of its market. */
export function liveLabelOf(live: LiveState, symbol: string, now: number): string | null {
  return liveLabel(live.status?.symbols[symbol], live.ticks.get(symbol), live.status?.delaySeconds[marketOf(symbol)], now);
}
