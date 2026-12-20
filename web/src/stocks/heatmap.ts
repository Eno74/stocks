// Watchlist heatmap (#33): one tile per watchlist symbol colored by its move over 1 day, 1 week or
// 1 month, sized by its market cap in a squarified treemap. The day comes from the cached quotes, the
// week and month from the stored-close returns, the caps from the stored fundamentals.
import { RETURN_PERIOD_LABELS } from './returns.ts';
import type { StockQuote, StockReturnPeriod, StockReturns, WatchFigures } from './model.ts';

export type HeatmapPeriod = Extract<StockReturnPeriod, '1d' | '1w' | '1m'>;

export const HEATMAP_PERIODS: readonly HeatmapPeriod[] = ['1d', '1w', '1m'];

export const HEATMAP_PERIOD_LABELS: Readonly<Record<HeatmapPeriod, string>> = {
  '1d': RETURN_PERIOD_LABELS['1d'],
  '1w': RETURN_PERIOD_LABELS['1w'],
  '1m': RETURN_PERIOD_LABELS['1m'],
};

/** The move in percent at which a tile takes its full color; smaller moves are paler. */
export const HEAT_FULL: Readonly<Record<HeatmapPeriod, number>> = { '1d': 3, '1w': 6, '1m': 12 };

export interface HeatTile {
  symbol: string;
  name: string;
  /** Percent (1.2 = +1.2%); null when unknown. */
  change: number | null;
  /** What the change is measured against, or why it is missing. */
  basis: string;
}

/**
 * The watchlist's tiles in watchlist order. The day's move is the quote's change over the previous
 * close; the week and month are the stored-close returns, which run up to each symbol's newest close.
 */
export function heatTiles(
  period: HeatmapPeriod,
  symbols: readonly string[],
  quotes: readonly StockQuote[],
  returns: readonly StockReturns[],
): HeatTile[] {
  const quoteOf = new Map(quotes.map((q) => [q.symbol, q] as const));
  const returnsOf = new Map(returns.map((r) => [r.symbol, r] as const));
  return symbols.map((symbol) => {
    const quote = quoteOf.get(symbol);
    const name = quote?.name ?? symbol;
    if (period === '1d') {
      if (quote === undefined) return { symbol, name, change: null, basis: '시세 없음' };
      if (quote.changeRate === null) return { symbol, name, change: null, basis: '전일 종가 없음' };
      return { symbol, name, change: quote.changeRate, basis: '전일 종가 대비 현재가' };
    }
    const row = returnsOf.get(symbol);
    if (row === undefined || row.date === null) return { symbol, name, change: null, basis: '일봉 없음' };
    const r = row.returns[period];
    if (r === null) return { symbol, name, change: null, basis: '그 기간의 일봉이 없음' };
    return { symbol, name, change: r.change * 100, basis: `${r.from} 종가 → ${row.date} 종가` };
  });
}

/** A tile's fill is at least this strong, so a small move still shows its direction. */
const HEAT_MIN = 10;
/** The fill at HEAT_FULL and beyond: the strongest where the tile's text still keeps 4.5:1 in either theme. */
const HEAT_MAX = 70;
/** From this fill on, the tile's text turns white in the dark theme (stocks.css .heat-tile.is-strong). */
export const HEAT_STRONG = 55;

/**
 * A tile's fill: the price-direction hue (up red, down blue) mixed into the page, stronger with the move
 * up to `HEAT_FULL`; `strength` is the percent of hue. Null when unknown or 0.00%.
 */
export function heatShade(change: number | null, period: HeatmapPeriod): { background: string; strength: number } | null {
  if (change === null || Math.abs(change) < 0.005) return null;
  const strength = Math.max(HEAT_MIN, Math.round(Math.min(1, Math.abs(change) / HEAT_FULL[period]) * HEAT_MAX));
  return { background: `color-mix(in srgb, var(${change > 0 ? '--up' : '--dn'}) ${strength}%, var(--paper))`, strength };
}

/** Tile weights of the treemap and what they rest on. */
export interface HeatWeights {
  /** One positive weight per tile, in tile order. */
  weights: number[];
  /** Tiles sized by their own market cap; the rest take the median of those. */
  sized: number;
}

/**
 * Each tile's weight: its market cap in won (a dollar cap times `usdKrw`). A tile without a cap (or a
 * dollar cap without the rate) takes the median of the others, so it shows at a middle size; without
 * any cap every tile has the same size.
 */
export function heatWeights(tiles: readonly HeatTile[], figures: readonly WatchFigures[], usdKrw: number | null): HeatWeights {
  const capOf = new Map(figures.map((f) => [f.symbol, f] as const));
  const caps = tiles.map((tile) => {
    const f = capOf.get(tile.symbol);
    if (f === undefined || f.marketCap === null || f.marketCap <= 0) return null;
    if (f.currency === 'KRW') return f.marketCap;
    return usdKrw === null ? null : f.marketCap * usdKrw;
  });
  const known = caps.filter((c) => c !== null).sort((a, b) => a - b);
  const lo = known[Math.floor((known.length - 1) / 2)];
  const hi = known[Math.ceil((known.length - 1) / 2)];
  const mid = lo === undefined || hi === undefined ? 1 : (lo + hi) / 2;
  return { weights: caps.map((c) => c ?? mid), sized: known.length };
}

/** A tile's place in the treemap as fractions of the box: left, top, width and height. */
export interface TreeRect {
  x: number;
  y: number;
  w: number;
  h: number;
}

/** The worst aspect ratio of a row of `areas` laid along a side of length `side`. */
function worstRatio(areas: readonly number[], side: number): number {
  const sum = areas.reduce((a, b) => a + b, 0);
  const max = Math.max(...areas);
  const min = Math.min(...areas);
  return Math.max((side * side * max) / (sum * sum), (sum * sum) / (side * side * min));
}

/**
 * Squarified treemap (Bruls, Huizing and van Wijk): the box `aspect` times as wide as tall is split into
 * one rectangle per weight, each with an area in proportion to its weight and as close to square as
 * the row allows. The biggest weights go first, from the top left. Rectangles come back in input order.
 */
export function treemap(weights: readonly number[], aspect: number): TreeRect[] {
  const total = weights.reduce((a, b) => a + b, 0);
  const out: TreeRect[] = weights.map(() => ({ x: 0, y: 0, w: 0, h: 0 }));
  if (total <= 0) return out;
  const order = weights.map((_, i) => i).sort((a, b) => (weights[b] as number) - (weights[a] as number) || a - b);
  const area = (i: number) => ((weights[i] as number) / total) * aspect;
  let x = 0;
  let y = 0;
  let w = aspect;
  let h = 1;
  const place = (row: readonly number[]) => {
    const sum = row.reduce((s, i) => s + area(i), 0);
    if (w >= h) {
      // A column at the left, its items stacked top to bottom.
      const t = sum / h;
      let at = y;
      for (const i of row) {
        const size = area(i) / t;
        out[i] = { x: x / aspect, y: at, w: t / aspect, h: size };
        at += size;
      }
      x += t;
      w -= t;
    } else {
      // A row at the top, its items left to right.
      const t = sum / w;
      let at = x;
      for (const i of row) {
        const size = area(i) / t;
        out[i] = { x: at / aspect, y, w: size / aspect, h: t };
        at += size;
      }
      y += t;
      h -= t;
    }
  };
  let row: number[] = [];
  for (const i of order) {
    const side = Math.min(w, h);
    const areas = row.map(area);
    if (row.length === 0 || worstRatio([...areas, area(i)], side) <= worstRatio(areas, side)) {
      row.push(i);
      continue;
    }
    place(row);
    row = [i];
  }
  if (row.length > 0) place(row);
  return out;
}

export interface HeatSummary {
  up: number;
  down: number;
  flat: number;
  /** Equal-weight mean move in percent over the tiles with a move; null without any. */
  mean: number | null;
}

/** How many rose, fell or did not move (0.00%), and their equal-weight mean. */
export function heatSummary(tiles: readonly HeatTile[]): HeatSummary {
  let up = 0;
  let down = 0;
  let flat = 0;
  let sum = 0;
  for (const { change } of tiles) {
    if (change === null) continue;
    sum += change;
    if (Math.abs(change) < 0.005) flat += 1;
    else if (change > 0) up += 1;
    else down += 1;
  }
  const measured = up + down + flat;
  return { up, down, flat, mean: measured === 0 ? null : sum / measured };
}
