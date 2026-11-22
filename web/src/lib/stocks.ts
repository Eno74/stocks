// Pure helpers for stock symbols, number formatting, portfolio totals and candle charts.
import type { Portfolio, StockCandle, StockCurrency, StockInterval } from './model.ts';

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

export function currencyOf(symbol: string): StockCurrency {
  return marketOf(symbol) === 'KR' ? 'KRW' : 'USD';
}

const KRW_FORMAT = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 0 });
const USD_FORMAT = new Intl.NumberFormat('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 });
const INDEX_FORMAT = new Intl.NumberFormat('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 });

function formatAbs(value: number, currency: StockCurrency): string {
  return currency === 'KRW' ? `${KRW_FORMAT.format(value)}원` : `$${USD_FORMAT.format(value)}`;
}

/** 71,200원 or $189.50. */
export function formatPrice(value: number, currency: StockCurrency): string {
  return value < 0 ? `-${formatAbs(-value, currency)}` : formatAbs(value, currency);
}

/** +1,200원 or -$0.50; null is a dash. */
export function formatSignedPrice(value: number | null, currency: StockCurrency): string {
  if (value === null) return '—';
  const abs = formatAbs(Math.abs(value), currency);
  if (abs === formatAbs(0, currency)) return abs;
  return `${value > 0 ? '+' : '-'}${abs}`;
}

/** +1.71%, -0.26%, 0.00%; null is a dash. */
export function formatRate(rate: number | null): string {
  if (rate === null) return '—';
  const text = Math.abs(rate).toFixed(2);
  if (text === '0.00') return '0.00%';
  return `${rate > 0 ? '+' : '-'}${text}%`;
}

export function formatIndex(value: number): string {
  return INDEX_FORMAT.format(value);
}

export function toneOf(value: number | null): 'up' | 'down' | 'flat' {
  if (value === null || value === 0) return 'flat';
  return value > 0 ? 'up' : 'down';
}

export interface PortfolioTotals {
  value: number;
  cost: number;
  profit: number;
  rate: number | null;
  excludedUsd: boolean;
  unpriced: number;
}

/** Sums every account in won; USD holdings use usdKrw and are left out when it is unknown. */
export function portfolioTotals(p: Portfolio): PortfolioTotals {
  let value = 0;
  let cost = 0;
  let excludedUsd = false;
  let unpriced = 0;
  for (const account of p.accounts) {
    for (const h of account.holdings) {
      let rate = 1;
      if (h.currency === 'USD') {
        if (p.usdKrw === null) {
          excludedUsd = true;
          continue;
        }
        rate = p.usdKrw;
      }
      if (h.marketValue === null) {
        unpriced += 1;
        continue;
      }
      value += h.marketValue * rate;
      cost += h.quantity * h.averagePrice * rate;
    }
  }
  const profit = value - cost;
  return { value, cost, profit, rate: cost === 0 ? null : profit / cost * 100, excludedUsd, unpriced };
}

export interface HoldingRow {
  symbol: string;
  name: string;
  currency: StockCurrency;
  quantity: number;
  /** Purchase cost in the holding's currency. */
  cost: number;
  price: number | null;
  /** Null when any account holding this symbol has no price. */
  marketValue: number | null;
  profitLoss: number | null;
  /** Market value in won; null without a price or, for dollars, without usdKrw. */
  valueKrw: number | null;
}

/** One row per symbol across every account, in first-seen order. */
export function holdingRows(p: Portfolio): HoldingRow[] {
  const rows = new Map<string, HoldingRow>();
  for (const account of p.accounts) {
    for (const h of account.holdings) {
      const row = rows.get(h.symbol) ?? {
        symbol: h.symbol, name: h.name, currency: h.currency, quantity: 0, cost: 0,
        price: h.price, marketValue: 0, profitLoss: 0, valueKrw: null,
      };
      row.quantity += h.quantity;
      row.cost += h.quantity * h.averagePrice;
      row.price ??= h.price;
      row.marketValue = row.marketValue === null || h.marketValue === null ? null : row.marketValue + h.marketValue;
      row.profitLoss = row.profitLoss === null || h.profitLoss === null ? null : row.profitLoss + h.profitLoss;
      rows.set(h.symbol, row);
    }
  }
  for (const row of rows.values()) {
    const rate = row.currency === 'KRW' ? 1 : p.usdKrw;
    row.valueKrw = row.marketValue === null || rate === null ? null : row.marketValue * rate;
  }
  return [...rows.values()];
}

export type ChartPeriodId = '1M' | '3M' | '6M' | '1Y' | '3Y';

export interface ChartPeriod {
  id: ChartPeriodId;
  /** Most recent candles shown per interval; an interval left out cannot cover the period. */
  bars: Partial<Record<StockInterval, number>>;
}

// Day candles reach back about 1.6 years, weeks about 3 years, months about 10 years.
export const CHART_PERIODS: readonly ChartPeriod[] = [
  { id: '1M', bars: { day: 21 } },
  { id: '3M', bars: { day: 63, week: 13 } },
  { id: '6M', bars: { day: 126, week: 26 } },
  { id: '1Y', bars: { day: 250, week: 52, month: 12 } },
  { id: '3Y', bars: { week: 156, month: 36 } },
];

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
