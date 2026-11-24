// Chart candles are kept in memory only: one entry per symbol and interval
// would soon exceed the localStorage quota.
import { getStockCandles } from '../lib/api.ts';
import type { StockCandle, StockInterval } from '../lib/model.ts';

const MAX_ENTRIES = 20;
const REUSE_MS = 10 * 60_000;

const entries = new Map<string, { candles: StockCandle[]; at: number }>();

/** Candles of one symbol, reused for 10 minutes. Failures are not remembered. */
export async function loadStockCandles(accountId: number, symbol: string, interval: StockInterval): Promise<StockCandle[]> {
  const key = `${accountId}|${symbol}|${interval}`;
  const hit = entries.get(key);
  if (hit !== undefined && Date.now() - hit.at < REUSE_MS) return hit.candles;
  const candles = await getStockCandles(symbol, interval);
  entries.delete(key);
  entries.set(key, { candles, at: Date.now() });
  while (entries.size > MAX_ENTRIES) {
    const oldest = entries.keys().next().value;
    if (oldest === undefined) break;
    entries.delete(oldest);
  }
  return candles;
}
