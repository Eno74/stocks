// One-month expected range of the stock tab: where the close 21 sessions ahead may land, from past
// volatility only. The spread and band shapes are the picks of `backtest -range` (#64) and
// `backtest -range -fan` (docs/architecture.md); every constant here is that study's 2019-2022 fit.
import type { StockCandle } from './model.ts';

const RANGE_SHORT = 60;
const RANGE_LONG = 250;
export const RANGE_HORIZON = 21;

/** Bands the card shows, inner to outer; the chart cone is the 80% one. */
export const RANGE_LEVELS = [0.5, 0.8, 0.95] as const;

/** Two-sided levels of the |z - median| quantile tables below (z: 21-session log return / sigma). */
const ABS_LEVELS = [0, 0.05, 0.1, 0.15, 0.2, 0.25, 0.3, 0.35, 0.4, 0.45, 0.5, 0.55, 0.6, 0.65, 0.7, 0.75, 0.8, 0.85, 0.9, 0.95, 0.98];

/** Distribution of z: its median, mean |z| and |z - median| quantiles on ABS_LEVELS (symmetric about the median). */
export interface RangeShape {
  median: number;
  meanAbs: number;
  abs: readonly number[];
}

/** The normal distribution in the same form, for under a year of closes. */
const NORMAL: RangeShape = {
  median: 0,
  meanAbs: 0.798,
  abs: [0, 0.063, 0.126, 0.189, 0.253, 0.319, 0.385, 0.454, 0.524, 0.598, 0.674, 0.755, 0.842, 0.935, 1.036, 1.15, 1.282, 1.44, 1.645, 1.96, 2.326],
};

/**
 * Fitted shapes of the blended sigma per market: 'quiet' without an expected earnings date in the
 * window, 'earnings' with one, 'all' when the symbol's schedule is unknown. Earnings windows are wider
 * and drift up (KR median +0.07 vs -0.04, US +0.23 vs +0.11).
 */
const SHAPES: Record<'KR' | 'US', Record<'all' | 'quiet' | 'earnings', RangeShape>> = {
  KR: {
    all: { median: 0, meanAbs: 0.793, abs: [0, 0.054, 0.108, 0.162, 0.216, 0.273, 0.331, 0.391, 0.454, 0.52, 0.591, 0.669, 0.751, 0.842, 0.946, 1.064, 1.21, 1.397, 1.666, 2.174, 2.938] },
    quiet: { median: -0.041, meanAbs: 0.786, abs: [0, 0.051, 0.105, 0.157, 0.21, 0.264, 0.32, 0.379, 0.439, 0.502, 0.573, 0.648, 0.731, 0.821, 0.922, 1.039, 1.185, 1.372, 1.643, 2.179, 3.043] },
    earnings: { median: 0.071, meanAbs: 0.808, abs: [0, 0.057, 0.112, 0.171, 0.23, 0.292, 0.354, 0.416, 0.483, 0.554, 0.63, 0.712, 0.798, 0.895, 0.998, 1.116, 1.259, 1.4423, 1.698, 2.159, 2.773] },
  },
  US: {
    all: { median: 0.142, meanAbs: 0.803, abs: [0, 0.054, 0.107, 0.161, 0.215, 0.27, 0.327, 0.387, 0.448, 0.512, 0.582, 0.656, 0.736, 0.823, 0.92, 1.033, 1.172, 1.351, 1.61, 2.087, 2.966] },
    quiet: { median: 0.105, meanAbs: 0.782, abs: [0, 0.05, 0.102, 0.153, 0.205, 0.258, 0.313, 0.37, 0.427, 0.491, 0.557, 0.63, 0.706, 0.792, 0.885, 0.992, 1.128, 1.303, 1.553, 2.002, 3.019] },
    earnings: { median: 0.233, meanAbs: 0.845, abs: [0, 0.061, 0.121, 0.18, 0.239, 0.299, 0.359, 0.422, 0.488, 0.556, 0.63, 0.708, 0.792, 0.884, 0.988, 1.107, 1.252, 1.437, 1.706, 2.221, 2.907] },
  },
};

export interface RangeBand {
  level: number;
  low: number;
  high: number;
}

export interface ExpectedRange {
  /** Close the range starts from. */
  close: number;
  /** 'blend': the 60-session and one-year variances averaged; 'short': under a year of closes, 60 sessions and a normal shape. */
  basis: 'blend' | 'short';
  /** Whether an expected earnings date falls in the window; null when the schedule is unknown. */
  earnings: boolean | null;
  /** Standard deviation of the 21-session log return. */
  sigma: number;
  shape: RangeShape;
  /** RANGE_LEVELS bands, inner first. */
  bands: RangeBand[];
  /** Ends of the 80% band (the chart cone). */
  low: number;
  high: number;
}

function sampleVariance(xs: readonly number[]): number {
  const mean = xs.reduce((sum, x) => sum + x, 0) / xs.length;
  return xs.reduce((sum, x) => sum + (x - mean) ** 2, 0) / (xs.length - 1);
}

/** Linear interpolation of ys on ascending xs at x, clamped to the ends. */
function interpolate(xs: readonly number[], ys: readonly number[], x: number): number {
  const last = xs.length - 1;
  if (x <= (xs[0] ?? 0)) return ys[0] ?? 0;
  if (x >= (xs[last] ?? 0)) return ys[last] ?? 0;
  let j = 1;
  while (j < last && (xs[j] ?? 0) < x) j++;
  const x0 = xs[j - 1] ?? 0;
  const x1 = xs[j] ?? 0;
  const y0 = ys[j - 1] ?? 0;
  const y1 = ys[j] ?? 0;
  return x1 === x0 ? y1 : y0 + ((x - x0) / (x1 - x0)) * (y1 - y0);
}

/** Quantile of z at probability p. */
function quantileOf(shape: RangeShape, p: number): number {
  const d = interpolate(ABS_LEVELS, shape.abs, Math.abs(2 * p - 1));
  return p < 0.5 ? shape.median - d : shape.median + d;
}

/** Probability that z ends at or below x; clamped to 1% and 99% where the tables end. */
function cdfOf(shape: RangeShape, x: number): number {
  const level = interpolate(shape.abs, ABS_LEVELS, Math.abs(x - shape.median));
  return x < shape.median ? (1 - level) / 2 : (1 + level) / 2;
}

/**
 * Range of the close 21 sessions after the last candle. sigma is sqrt(21) times the daily log-return
 * standard deviation with its variance the mean of the last 60 and last 250 sessions' sample
 * variances (volatility drifts back toward its one-year level); the band ends are that sigma times
 * the fitted quantiles of the market's shape, chosen by `earnings` (an expected earnings date within
 * the window, null if unknown). Under 250 returns: the 60-session sigma with normal quantiles.
 */
export function expectedRange(daily: readonly StockCandle[], market: 'KR' | 'US', earnings: boolean | null): ExpectedRange | null {
  if (daily.length < RANGE_SHORT + 1) return null;
  const recent = daily.slice(-(RANGE_LONG + 1));
  const returns: number[] = [];
  for (let i = 1; i < recent.length; i++) {
    const prev = recent[i - 1]?.close ?? 0;
    const cur = recent[i]?.close ?? 0;
    if (prev <= 0 || cur <= 0) return null;
    returns.push(Math.log(cur / prev));
  }
  const short = sampleVariance(returns.slice(-RANGE_SHORT));
  const basis = returns.length >= RANGE_LONG ? 'blend' : 'short';
  const variance = basis === 'blend' ? (short + sampleVariance(returns)) / 2 : short;
  const sigma = Math.sqrt(variance * RANGE_HORIZON);
  const shape = basis === 'short' ? NORMAL : SHAPES[market][earnings === null ? 'all' : earnings ? 'earnings' : 'quiet'];
  const close = recent[recent.length - 1]?.close ?? 0;
  const bands = RANGE_LEVELS.map((level) => ({
    level,
    low: priceOf(close, sigma, shape, (1 - level) / 2, 1),
    high: priceOf(close, sigma, shape, (1 + level) / 2, 1),
  }));
  const cone = bands[1] ?? { low: close, high: close };
  return { close, basis, earnings: basis === 'short' ? null : earnings, sigma, shape, bands, low: cone.low, high: cone.high };
}

/**
 * Price at probability p of the shape after `fraction` of the 21-session horizon: the spread grows with
 * the square root of time, so at fraction 1 it is exactly the card's band end.
 */
function priceOf(close: number, sigma: number, shape: RangeShape, p: number, fraction: number): number {
  return close * Math.exp(sigma * Math.sqrt(fraction) * quantileOf(shape, p));
}

/** The price below which the close ends with probability p after `fraction` (0 to 1) of the horizon. */
export function quantilePrice(range: ExpectedRange, p: number, fraction: number): number {
  return priceOf(range.close, range.sigma, range.shape, p, fraction);
}

/** Probability that the close 21 sessions ahead is at or above price (0.01 to 0.99). */
export function chanceAbove(range: ExpectedRange, price: number): number {
  if (price <= 0 || range.close <= 0) return 0.99;
  if (range.sigma === 0) return price <= range.close ? 0.99 : 0.01;
  return 1 - cdfOf(range.shape, Math.log(price / range.close) / range.sigma);
}

/** Mean absolute move to the close 21 sessions ahead, as a fraction of the close. */
export function typicalMove(range: ExpectedRange): number {
  return Math.exp(range.sigma * range.shape.meanAbs) - 1;
}
