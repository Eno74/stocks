// Chart candles are kept in memory only: one entry per symbol and interval
// would soon exceed the localStorage quota.
import { getStockCandles } from './api.ts';
import type { StockCandle, StockInterval } from './model.ts';
import { isMinuteInterval } from './stocks.ts';

const MAX_ENTRIES = 20;
const REUSE_MS = 10 * 60_000;
/** The server refetches a minute series' newest page after 30 seconds. */
const MINUTE_REUSE_MS = 30_000;

const entries = new Map<string, { candles: StockCandle[]; at: number }>();

/**
 * Candles of one symbol, reused for 10 minutes (minute candles of the newest `days` trading dates for
 * 30 seconds). Failures are not remembered.
 */
export async function loadStockCandles(accountId: number, symbol: string, interval: StockInterval, days = 1): Promise<StockCandle[]> {
  const minute = isMinuteInterval(interval);
  const key = `${accountId}|${symbol}|${interval}${minute ? `|${days}` : ''}`;
  const hit = entries.get(key);
  if (hit !== undefined && Date.now() - hit.at < (minute ? MINUTE_REUSE_MS : REUSE_MS)) return hit.candles;
  const candles = await getStockCandles(symbol, interval, days);
  entries.delete(key);
  entries.set(key, { candles, at: Date.now() });
  while (entries.size > MAX_ENTRIES) {
    const oldest = entries.keys().next().value;
    if (oldest === undefined) break;
    entries.delete(oldest);
  }
  return candles;
}
