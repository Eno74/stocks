import { describe, expect, it } from 'vitest';
import { heatGroups, heatShade, heatSummary, heatTiles, type HeatTile } from './heatmap.ts';
import type { StockQuote, StockReturnPeriod, StockReturns } from './model.ts';

function quote(symbol: string, changeRate: number | null): StockQuote {
  return {
    symbol,
    name: `${symbol} Co`,
    market: 'X',
    currency: 'USD',
    price: 100,
    previousClose: changeRate === null ? null : 100,
    change: changeRate,
    changeRate,
    at: '2026-12-04T15:00:00Z',
  };
}

function row(symbol: string, changes: Partial<Record<StockReturnPeriod, number>>, date: string | null = '2026-12-04'): StockReturns {
  const at = (id: StockReturnPeriod) => (changes[id] === undefined ? null : { from: '2026-11-27', change: changes[id] });
  return {
    symbol,
    date,
    close: date === null ? null : 100,
    returns: { '1d': at('1d'), '1w': at('1w'), '1m': at('1m'), '3m': at('3m'), '6m': at('6m'), '1y': at('1y'), ytd: at('ytd') },
  };
}

const tile = (symbol: string, change: number | null): HeatTile => ({ symbol, name: symbol, change, basis: '' });

describe('heatTiles', () => {
  const symbols = ['AAA', 'BBB', 'CCC'];

  it('takes the day from the quotes, in watchlist order, unknown without a quote or previous close', () => {
    const tiles = heatTiles('1d', symbols, [quote('BBB', null), quote('AAA', -1.5)], [row('AAA', { '1d': 0.2 })]);
    expect(tiles.map((t) => [t.symbol, t.name, t.change])).toEqual([
      ['AAA', 'AAA Co', -1.5],
      ['BBB', 'BBB Co', null],
      ['CCC', 'CCC', null],
    ]);
  });

  it('takes the week and month from the stored-close returns in percent', () => {
    const returns = [row('AAA', { '1w': 0.031, '1m': -0.12 }), row('BBB', { '1m': 0.05 }), row('CCC', {}, null)];
    const week = heatTiles('1w', symbols, [], returns);
    expect(week.map((t) => t.change)).toEqual([3.1, null, null]);
    expect(week[0]?.basis).toBe('2026-11-27 종가 → 2026-12-04 종가');
    expect(week[2]?.basis).toBe('일봉 없음');
    const month = heatTiles('1m', symbols, [], returns);
    expect(month[0]?.change).toBeCloseTo(-12);
    expect(month[1]?.change).toBeCloseTo(5);
  });
});

describe('heatGroups', () => {
  it('splits 국내 from 미국, highest first, unknown last, ties in watchlist order', () => {
    const groups = heatGroups([tile('AAA', 1), tile('005930', null), tile('BBB', null), tile('000660', -2), tile('CCC', 3), tile('DDD', 1)]);
    expect(groups.map((g) => [g.label, g.tiles.map((t) => t.symbol)])).toEqual([
      ['국내', ['000660', '005930']],
      ['미국', ['CCC', 'AAA', 'DDD', 'BBB']],
    ]);
  });

  it('leaves out a market without symbols', () => {
    expect(heatGroups([tile('AAA', 1)]).map((g) => g.market)).toEqual(['US']);
  });
});

describe('heatShade', () => {
  it('has no color for an unknown or 0.00% move', () => {
    expect(heatShade(null, '1d')).toBeUndefined();
    expect(heatShade(0.004, '1d')).toBeUndefined();
  });

  it('colors up red and down blue, full at the period scale and beyond', () => {
    expect(heatShade(3, '1d')).toBe('color-mix(in srgb, var(--stocks-up) 70%, transparent)');
    expect(heatShade(-9, '1d')).toBe('color-mix(in srgb, var(--stocks-down) 70%, transparent)');
    expect(heatShade(3, '1m')).toBe('color-mix(in srgb, var(--stocks-up) 18%, transparent)');
  });

  it('keeps a small move visible', () => {
    expect(heatShade(0.01, '1d')).toBe('color-mix(in srgb, var(--stocks-up) 8%, transparent)');
  });
});

describe('heatSummary', () => {
  it('counts the moves and averages the known ones at equal weight', () => {
    expect(heatSummary([tile('A', 2), tile('B', -1), tile('C', 0), tile('D', null), tile('E', 5)])).toEqual({ up: 2, down: 1, flat: 1, mean: 1.5 });
  });

  it('has no mean without a known move', () => {
    expect(heatSummary([tile('A', null)])).toEqual({ up: 0, down: 0, flat: 0, mean: null });
  });
});
