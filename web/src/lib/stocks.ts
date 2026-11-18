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

export interface ChartPeriod {
  label: string;
  /** Number of most recent candles; null shows all. */
  bars: number | null;
  default?: true;
}

export const CHART_PERIODS: Readonly<Record<StockInterval, readonly ChartPeriod[]>> = {
  day: [
    { label: '3개월', bars: 63 },
    { label: '6개월', bars: 126, default: true },
    { label: '1년', bars: null },
  ],
  week: [
    { label: '1년', bars: 52, default: true },
    { label: '3년', bars: null },
  ],
  month: [
    { label: '5년', bars: 60 },
    { label: '10년', bars: null, default: true },
  ],
};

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
  yOf: (price: number) => number;
}

/** Lays candles out left to right; x is each bar's center. */
export function candleGeometry(candles: readonly StockCandle[], box: ChartBox): CandleGeometry {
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
  return { bars, min, max, yOf };
}
