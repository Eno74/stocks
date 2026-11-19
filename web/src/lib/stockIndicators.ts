// Pure chart indicators over oldest-first candles. Too little history gives null, never a guess.
import type { StockCandle } from './model.ts';

/** Simple moving average of closes; entries before the window fills are null. */
export function movingAverage(candles: readonly StockCandle[], period: number): (number | null)[] {
  const out: (number | null)[] = new Array(candles.length).fill(null);
  if (!Number.isInteger(period) || period < 1) return out;
  let sum = 0;
  for (let i = 0; i < candles.length; i++) {
    sum += candles[i]?.close ?? 0;
    if (i >= period) sum -= candles[i - period]?.close ?? 0;
    if (i >= period - 1) out[i] = sum / period;
  }
  return out;
}

/** Latest value of a series, or null when it is empty or not yet filled. */
export function lastValue(series: readonly (number | null)[]): number | null {
  return series.length === 0 ? null : (series[series.length - 1] ?? null);
}

/** True when the latest averages are strictly descending in period order (5 > 20 > 60 by default). */
export function isMaAligned(candles: readonly StockCandle[], periods: readonly number[] = [5, 20, 60]): boolean | null {
  const values = periods.map((p) => lastValue(movingAverage(candles, p)));
  if (values.length < 2 || values.some((v) => v === null)) return null;
  return values.every((v, i) => i === 0 || (values[i - 1] ?? 0) > (v ?? 0));
}

/** Average true range with Wilder smoothing; needs period + 1 candles. */
export function atr(candles: readonly StockCandle[], period = 14): number | null {
  if (period < 1 || candles.length < period + 1) return null;
  const ranges: number[] = [];
  for (let i = 1; i < candles.length; i++) {
    const c = candles[i];
    const prev = candles[i - 1];
    if (c === undefined || prev === undefined) continue;
    ranges.push(Math.max(c.high - c.low, Math.abs(c.high - prev.close), Math.abs(c.low - prev.close)));
  }
  let value = ranges.slice(0, period).reduce((sum, r) => sum + r, 0) / period;
  for (let i = period; i < ranges.length; i++) value = (value * (period - 1) + (ranges[i] ?? 0)) / period;
  return value;
}

export interface ExpectedRange {
  /** Close the range starts from. */
  close: number;
  low: number;
  high: number;
  /** Log-return standard deviation over the horizon. */
  sigma: number;
}

/**
 * One-sigma (about 68%) range after `horizon` sessions: the sample standard deviation of the
 * last `sessions` daily log returns, scaled by sqrt(horizon), applied as close * exp(±sigma).
 */
export function expectedRange(daily: readonly StockCandle[], sessions = 60, horizon = 21): ExpectedRange | null {
  if (sessions < 2 || daily.length < sessions + 1) return null;
  const recent = daily.slice(-(sessions + 1));
  const returns: number[] = [];
  for (let i = 1; i < recent.length; i++) {
    const prev = recent[i - 1]?.close ?? 0;
    const cur = recent[i]?.close ?? 0;
    if (prev <= 0 || cur <= 0) return null;
    returns.push(Math.log(cur / prev));
  }
  const mean = returns.reduce((sum, r) => sum + r, 0) / returns.length;
  const variance = returns.reduce((sum, r) => sum + (r - mean) ** 2, 0) / (returns.length - 1);
  const sigma = Math.sqrt(variance) * Math.sqrt(horizon);
  const close = recent[recent.length - 1]?.close ?? 0;
  return { close, low: close * Math.exp(-sigma), high: close * Math.exp(sigma), sigma };
}

export interface IchimokuLines {
  tenkan: (number | null)[];
  kijun: (number | null)[];
  /** Leading spans, already shifted forward so index i holds the cloud drawn at candle i. */
  spanA: (number | null)[];
  spanB: (number | null)[];
}

function midpoints(candles: readonly StockCandle[], period: number): (number | null)[] {
  return candles.map((_, i) => {
    if (i < period - 1) return null;
    let high = -Infinity;
    let low = Infinity;
    for (let j = i - period + 1; j <= i; j++) {
      high = Math.max(high, candles[j]?.high ?? -Infinity);
      low = Math.min(low, candles[j]?.low ?? Infinity);
    }
    return (high + low) / 2;
  });
}

/** Ichimoku conversion (9), base (26) and leading spans (26 / 52, shifted 26 forward). */
export function ichimoku(candles: readonly StockCandle[], conversion = 9, base = 26, leading = 52): IchimokuLines {
  const tenkan = midpoints(candles, conversion);
  const kijun = midpoints(candles, base);
  const slow = midpoints(candles, leading);
  const shift = base;
  const spanA = candles.map((_, i) => {
    const t = tenkan[i - shift];
    const k = kijun[i - shift];
    return t == null || k == null ? null : (t + k) / 2;
  });
  const spanB = candles.map((_, i) => slow[i - shift] ?? null);
  return { tenkan, kijun, spanA, spanB };
}

export type CloudPosition = 'above' | 'inside' | 'below';

/** Where the latest close sits against the cloud drawn at the latest candle. */
export function cloudPosition(candles: readonly StockCandle[]): CloudPosition | null {
  const last = candles.length - 1;
  const close = candles[last]?.close;
  if (close === undefined) return null;
  const { spanA, spanB } = ichimoku(candles);
  const a = spanA[last];
  const b = spanB[last];
  if (a == null || b == null) return null;
  if (close > Math.max(a, b)) return 'above';
  if (close < Math.min(a, b)) return 'below';
  return 'inside';
}

const DAY_MS = 86_400_000;
/** History may start up to a week after the one-year mark (holidays, the first trading day). */
const YEAR_SLACK_DAYS = 7;

function dayOf(date: string): number {
  return Date.parse(`${date}T00:00:00Z`);
}

/** Lowest low and highest high in the year up to the latest candle; null when history is shorter than a year. */
export function fiftyTwoWeekRange(daily: readonly StockCandle[]): { low: number; high: number } | null {
  const first = daily[0];
  const last = daily[daily.length - 1];
  if (first === undefined || last === undefined) return null;
  const end = dayOf(last.date);
  const start = end - 365 * DAY_MS;
  if (Number.isNaN(end) || dayOf(first.date) > start + YEAR_SLACK_DAYS * DAY_MS) return null;
  let low = Infinity;
  let high = -Infinity;
  for (const c of daily) {
    if (dayOf(c.date) <= start) continue;
    low = Math.min(low, c.low);
    high = Math.max(high, c.high);
  }
  return low === Infinity ? null : { low, high };
}

/** Latest volume as a percentage of the average of the `period` candles before it. */
export function volumeRatio(candles: readonly StockCandle[], period = 20): number | null {
  if (period < 1 || candles.length < period + 1) return null;
  const last = candles[candles.length - 1];
  const before = candles.slice(-(period + 1), -1);
  const mean = before.reduce((sum, c) => sum + c.volume, 0) / period;
  if (last === undefined || mean <= 0) return null;
  return last.volume / mean * 100;
}
