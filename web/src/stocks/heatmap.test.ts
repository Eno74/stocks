import { describe, expect, it } from 'vitest';
import { heatShade, heatSummary, heatTiles, type HeatTile, heatWeights, treemap } from './heatmap.ts';
import type { StockQuote, StockReturnPeriod, StockReturns, WatchFigures } from './model.ts';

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

describe('heatShade', () => {
  it('has no color for an unknown or 0.00% move', () => {
    expect(heatShade(null, '1d')).toBeNull();
    expect(heatShade(0.004, '1d')).toBeNull();
  });

  it('colors up red and down blue, full at the period scale and beyond', () => {
    expect(heatShade(3, '1d')).toEqual({ background: 'color-mix(in srgb, var(--up) 70%, var(--paper))', strength: 70 });
    expect(heatShade(-9, '1d')?.background).toBe('color-mix(in srgb, var(--dn) 70%, var(--paper))');
    expect(heatShade(3, '1m')?.strength).toBe(18);
  });

  it('keeps a small move visible', () => {
    expect(heatShade(0.01, '1d')?.strength).toBe(10);
  });
});

describe('heatWeights', () => {
  const figures = (symbol: string, currency: 'KRW' | 'USD', marketCap: number | null): WatchFigures =>
    ({ symbol, currency, marketCap, capDate: marketCap === null ? null : '2026-12-18', closes: [] });

  it('sizes by the market cap in won, a missing cap at the median of the others', () => {
    const tiles = [tile('005930', 1), tile('AAA', 1), tile('BBB', 1), tile('CCC', 1)];
    const got = heatWeights(tiles, [figures('005930', 'KRW', 4e12), figures('AAA', 'USD', 1e9), figures('BBB', 'USD', null)], 1400);
    expect(got).toEqual({ weights: [4e12, 1.4e12, 2.7e12, 2.7e12], sized: 2 });
  });

  it('gives a dollar cap no size without the rate, and every tile the same size without any cap', () => {
    expect(heatWeights([tile('AAA', 1), tile('005930', 1)], [figures('AAA', 'USD', 1e9), figures('005930', 'KRW', 5e12)], null))
      .toEqual({ weights: [5e12, 5e12], sized: 1 });
    expect(heatWeights([tile('AAA', 1), tile('BBB', 1)], [], 1400)).toEqual({ weights: [1, 1], sized: 0 });
  });
});

describe('treemap', () => {
  const area = (r: { w: number; h: number }) => r.w * r.h;

  it('gives every weight its share of the box, inside the box and without overlap', () => {
    const weights = [6, 6, 4, 3, 2, 2, 1];
    const rects = treemap(weights, 2.5);
    const total = weights.reduce((a, b) => a + b, 0);
    rects.forEach((r, i) => {
      expect(area(r)).toBeCloseTo((weights[i] as number) / total, 9);
      expect(r.x).toBeGreaterThanOrEqual(-1e-9);
      expect(r.y).toBeGreaterThanOrEqual(-1e-9);
      expect(r.x + r.w).toBeLessThanOrEqual(1 + 1e-9);
      expect(r.y + r.h).toBeLessThanOrEqual(1 + 1e-9);
    });
    for (const [i, a] of rects.entries()) {
      for (const b of rects.slice(i + 1)) {
        const overlap = Math.max(0, Math.min(a.x + a.w, b.x + b.w) - Math.max(a.x, b.x)) * Math.max(0, Math.min(a.y + a.h, b.y + b.h) - Math.max(a.y, b.y));
        expect(overlap).toBeLessThan(1e-9);
      }
    }
  });

  it('puts the biggest weight at the top left and returns the rectangles in input order', () => {
    const rects = treemap([1, 8, 1], 2);
    expect(rects[1]).toMatchObject({ x: 0, y: 0 });
    expect(rects[1]?.h).toBeCloseTo(1);
    expect(area(rects[0] as { w: number; h: number })).toBeCloseTo(0.1);
  });

  it('keeps tiles near square in a wide box', () => {
    const rects = treemap([1, 1, 1, 1], 4);
    for (const r of rects) expect((r.w * 4) / r.h).toBeCloseTo(1);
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
