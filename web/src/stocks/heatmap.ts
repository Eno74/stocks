// Watchlist heatmap (#33): one tile per watchlist symbol colored by its move over 1 day, 1 week or
// 1 month. The day comes from the cached quotes, the week and month from the stored-close returns.
import { RETURN_PERIOD_LABELS } from './returns.ts';
import type { StockQuote, StockReturnPeriod, StockReturns } from './model.ts';
import { marketOf } from './stocks.ts';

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

export interface HeatGroup {
  market: 'KR' | 'US';
  label: string;
  tiles: HeatTile[];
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

/** Tiles by market (국내 first), each highest move first; unknown moves last, ties in watchlist order. */
export function heatGroups(tiles: readonly HeatTile[]): HeatGroup[] {
  const groups: HeatGroup[] = [
    { market: 'KR', label: '국내', tiles: [] },
    { market: 'US', label: '미국', tiles: [] },
  ];
  for (const tile of tiles) groups[marketOf(tile.symbol) === 'KR' ? 0 : 1]?.tiles.push(tile);
  for (const group of groups) {
    group.tiles.sort((a, b) => {
      if (a.change === null || b.change === null) return a.change === b.change ? 0 : a.change === null ? 1 : -1;
      return b.change - a.change;
    });
  }
  return groups.filter((g) => g.tiles.length > 0);
}

/**
 * A tile's background: the price-direction hue (up red, down blue), stronger with the move up to
 * `HEAT_FULL`; none when unknown or 0.00%.
 */
export function heatShade(change: number | null, period: HeatmapPeriod): string | undefined {
  if (change === null || Math.abs(change) < 0.005) return undefined;
  const strength = Math.max(8, Math.round(Math.min(1, Math.abs(change) / HEAT_FULL[period]) * 70));
  return `color-mix(in srgb, var(${change > 0 ? '--stocks-up' : '--stocks-down'}) ${strength}%, transparent)`;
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
