// Pure helpers for stock symbols, number formatting and candle charts.
import type { DailyInterval, MinuteInterval, StockCandle, StockCurrency, StockInterval } from './model.ts';
import { formatChangeRate, formatKrw, formatUsd, MINUS, MISSING } from '../lib/format.ts';
import { stocksHash } from '../lib/route.ts';

const SYMBOL_RE = /^[0-9A-Z][0-9A-Z.-]{0,11}$/;
const KR_SYMBOL_RE = /^[0-9][0-9A-Z]{5}$/;

export function isStockSymbol(value: string): boolean {
  return SYMBOL_RE.test(value);
}

export function normalizeSymbol(input: string): string {
  return input.trim().toUpperCase();
}

export function marketOf(symbol: string): 'KR' | 'US' {
  return KR_SYMBOL_RE.test(symbol) ? 'KR' : 'US';
}

/**
 * The hash of a symbol's analysis screen, a stock's or an ETF's; null when that screen cannot show it (a
 * symbol it does not take, or one it would read as the other market's than `market`).
 */
export function analysisHash(symbol: string, market: 'KR' | 'US' = marketOf(symbol)): string | null {
  return isStockSymbol(symbol) && marketOf(symbol) === market ? stocksHash('stock', symbol) : null;
}

export function currencyOf(symbol: string): StockCurrency {
  return marketOf(symbol) === 'KR' ? 'KRW' : 'USD';
}

const INDEX_FORMAT = new Intl.NumberFormat('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 });

function formatAbs(value: number, currency: StockCurrency): string {
  return currency === 'KRW' ? formatKrw(value) : formatUsd(value);
}

/** 71,200원 or $189.50; negative with the minus sign. */
export function formatPrice(value: number, currency: StockCurrency): string {
  return value < 0 ? `${MINUS}${formatAbs(-value, currency)}` : formatAbs(value, currency);
}

/** +1,200원 or −$0.50; null is a dash. */
export function formatSignedPrice(value: number | null, currency: StockCurrency): string {
  if (value === null) return MISSING;
  const abs = formatAbs(Math.abs(value), currency);
  if (abs === formatAbs(0, currency)) return abs;
  return `${value > 0 ? '+' : MINUS}${abs}`;
}

/** +1.71%, −0.26%, 0.00%; null is a dash. */
export const formatRate = formatChangeRate;

export function formatIndex(value: number): string {
  return INDEX_FORMAT.format(value);
}

export function toneOf(value: number | null): 'up' | 'down' | 'flat' {
  if (value === null || value === 0) return 'flat';
  return value > 0 ? 'up' : 'down';
}

export type ChartPeriodId = '1M' | '3M' | '6M' | '1Y' | '3Y';

export interface ChartPeriod {
  id: ChartPeriodId;
  /** Most recent candles shown per interval; an interval left out cannot cover the period. */
  bars: Partial<Record<DailyInterval, number>>;
}

// Day candles reach back about 1.6 years, weeks about 3 years, months about 10 years.
export const CHART_PERIODS: readonly ChartPeriod[] = [
  { id: '1M', bars: { day: 21 } },
  { id: '3M', bars: { day: 63, week: 13 } },
  { id: '6M', bars: { day: 126, week: 26 } },
  { id: '1Y', bars: { day: 250, week: 52, month: 12 } },
  { id: '3Y', bars: { week: 156, month: 36 } },
];

export interface MinutePeriod {
  id: '1D' | '5D';
  /** Trading dates asked of the server, newest first; every returned candle is shown. */
  days: number;
  intervals: readonly MinuteInterval[];
}

// One-minute bars of five US trading dates would be about 7,000 candles, too many to draw.
export const MINUTE_PERIODS: readonly MinutePeriod[] = [
  { id: '1D', days: 1, intervals: ['1m', '5m', '15m'] },
  { id: '5D', days: 5, intervals: ['5m', '15m'] },
];

export const MINUTE_LENGTH: Readonly<Record<MinuteInterval, number>> = { '1m': 1, '5m': 5, '15m': 15 };

export function isMinuteInterval(interval: StockInterval): interval is MinuteInterval {
  return interval === '1m' || interval === '5m' || interval === '15m';
}

/** A period button: minute periods first, then the daily ones. */
export type PeriodId = MinutePeriod['id'] | ChartPeriodId;

export const PERIOD_IDS: readonly PeriodId[] = [...MINUTE_PERIODS.map((p) => p.id), ...CHART_PERIODS.map((p) => p.id)];

/** Intervals a period can show, finest first. */
export function periodIntervals(id: PeriodId): readonly StockInterval[] {
  const minute = MINUTE_PERIODS.find((p) => p.id === id);
  if (minute !== undefined) return minute.intervals;
  const daily = CHART_PERIODS.find((p) => p.id === id);
  return daily === undefined ? [] : (['day', 'week', 'month'] as const).filter((i) => daily.bars[i] !== undefined);
}

export function periodCandles(candles: readonly StockCandle[], bars: number | null): StockCandle[] {
  return bars === null ? [...candles] : candles.slice(-bars);
}

export interface ChartBox {
  width: number;
  height: number;
  padLeft: number;
  padRight: number;
  padTop: number;
  padBottom: number;
}

export interface CandleBar {
  x: number;
  width: number;
  wickTop: number;
  wickBottom: number;
  bodyTop: number;
  bodyHeight: number;
  up: boolean;
}

export interface CandleGeometry {
  bars: CandleBar[];
  min: number;
  max: number;
  /** Horizontal distance between bar centers. */
  step: number;
  yOf: (price: number) => number;
}

export interface GeometryOptions {
  /** Extra prices the vertical scale must cover (an expected range, for example). */
  include?: readonly number[];
  /** Fraction of the price span added above and below. */
  padRatio?: number;
}

/** Lays candles out left to right; x is each bar's center. */
export function candleGeometry(candles: readonly StockCandle[], box: ChartBox, options: GeometryOptions = {}): CandleGeometry {
  const { width, height, padLeft, padRight, padTop, padBottom } = box;
  let min = Infinity;
  let max = -Infinity;
  for (const c of candles) {
    min = Math.min(min, c.low);
    max = Math.max(max, c.high);
  }
  if (candles.length === 0) {
    min = 0;
    max = 1;
  }
  for (const price of options.include ?? []) {
    min = Math.min(min, price);
    max = Math.max(max, price);
  }
  const pad = (max - min) * (options.padRatio ?? 0);
  min -= pad;
  max += pad;
  const plotHeight = height - padTop - padBottom;
  const span = max - min;
  const yOf = (price: number) => span === 0
    ? padTop + plotHeight / 2
    : padTop + (max - price) / span * plotHeight;
  const step = candles.length === 0 ? 0 : (width - padLeft - padRight) / candles.length;
  const barWidth = Math.max(1, step * 0.7);
  const bars = candles.map((c, i): CandleBar => {
    const top = yOf(Math.max(c.open, c.close));
    const bottom = yOf(Math.min(c.open, c.close));
    return {
      x: padLeft + step * (i + 0.5),
      width: barWidth,
      wickTop: yOf(c.high),
      wickBottom: yOf(c.low),
      bodyTop: top,
      bodyHeight: Math.max(1, bottom - top),
      up: c.close >= c.open,
    };
  });
  return { bars, min, max, step, yOf };
}

/**
 * Moves label centers (sorted top to bottom) apart by at least `gap` while keeping their order and,
 * when there is room, keeping them within `top`..`bottom`.
 */
export function spreadLabels(ys: readonly number[], gap: number, top: number, bottom: number): number[] {
  const out = ys.map((y) => Math.min(Math.max(y, top), bottom));
  for (let i = 1; i < out.length; i++) out[i] = Math.max(out[i] ?? 0, (out[i - 1] ?? 0) + gap);
  const last = out.length - 1;
  if (last >= 0 && (out[last] ?? 0) > bottom) {
    out[last] = bottom;
    for (let i = last - 1; i >= 0; i--) out[i] = Math.min(out[i] ?? 0, (out[i + 1] ?? 0) - gap);
    // Too little room for every label: start from the top and let the last ones run past the bottom.
    if ((out[0] ?? 0) < top) {
      out[0] = top;
      for (let i = 1; i < out.length; i++) out[i] = Math.max(out[i] ?? 0, (out[i - 1] ?? 0) + gap);
    }
  }
  return out;
}

/** SVG polyline points for values spread over width × height; a flat series is a middle line. */
export function sparklinePoints(values: readonly number[], width: number, height: number): string {
  if (values.length < 2) return '';
  const min = Math.min(...values);
  const span = Math.max(...values) - min;
  const step = width / (values.length - 1);
  return values
    .map((v, i) => `${(i * step).toFixed(1)},${(span === 0 ? height / 2 : height - (v - min) / span * height).toFixed(1)}`)
    .join(' ');
}
