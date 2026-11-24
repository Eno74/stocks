import { describe, expect, it } from 'vitest';
import { chanceAbove, expectedRange, quantilePrice, typicalMove } from './expectedRange.ts';
import { addSessions } from './marketSchedule.ts';
import type { StockCandle } from './model.ts';

const START = Date.parse('2025-01-01T00:00:00Z');
const r = Math.log(1.1);

/** Daily candles from 100 whose log returns alternate +step(i), -step(i): window variances are known in closed form. */
function alternating(returns: number, step: (i: number) => number): StockCandle[] {
  const closes = [100];
  for (let i = 0; i < returns; i++) closes.push((closes[i] ?? 0) * Math.exp((i % 2 === 0 ? 1 : -1) * step(i)));
  return closes.map((close, i) => ({
    date: new Date(START + i * 86_400_000).toISOString().slice(0, 10),
    open: close,
    high: close,
    low: close,
    close,
    volume: 1,
  }));
}

// 300 returns: the last 60 are ±2r, the 190 before them ±r (older ones fall outside the year).
const YEAR = alternating(300, (i) => (i >= 240 ? 2 * r : r));
const YEAR_SIGMA = Math.sqrt(((60 * 4 * r * r / 59 + (60 * 4 * r * r + 190 * r * r) / 249) / 2) * 21);

describe('expectedRange', () => {
  it('is null without 61 closes', () => {
    expect(expectedRange(alternating(59, () => r), 'KR', false)).toBeNull();
  });

  it('uses the 60-session sigma with normal quantiles under a year of closes', () => {
    const range = expectedRange(alternating(100, () => r), 'US', true);
    const sigma = Math.sqrt((60 * r * r / 59) * 21);
    const close = range?.close ?? 0;
    expect(range?.basis).toBe('short');
    expect(range?.earnings).toBeNull();
    expect(range?.sigma).toBeCloseTo(sigma);
    expect(range?.bands[1]?.low).toBeCloseTo(close * Math.exp(-1.282 * sigma), 3);
    expect(range?.bands[1]?.high).toBeCloseTo(close * Math.exp(1.282 * sigma), 3);
  });

  it('blends the 60 and 250-session variances and places the bands on the market shape', () => {
    const range = expectedRange(YEAR, 'KR', false);
    const close = range?.close ?? 0;
    expect(range?.basis).toBe('blend');
    expect(range?.sigma).toBeCloseTo(YEAR_SIGMA);
    // KR without earnings: median -0.041, |z - median| 1.185 at 80% and 2.179 at 95%.
    expect(range?.low).toBeCloseTo(close * Math.exp(YEAR_SIGMA * (-0.041 - 1.185)));
    expect(range?.high).toBeCloseTo(close * Math.exp(YEAR_SIGMA * (-0.041 + 1.185)));
    expect(range?.bands[2]?.high).toBeCloseTo(close * Math.exp(YEAR_SIGMA * (-0.041 + 2.179)));
    expect(range?.bands.map((b) => b.level)).toEqual([0.5, 0.8, 0.95]);
  });

  it('widens and lifts the 80% band when earnings fall in the window', () => {
    const quiet = expectedRange(YEAR, 'US', false);
    const earnings = expectedRange(YEAR, 'US', true);
    const unknown = expectedRange(YEAR, 'US', null);
    const width = (x: typeof quiet) => Math.log((x?.high ?? 1) / (x?.low ?? 1));
    expect(width(earnings)).toBeGreaterThan(width(quiet));
    expect(earnings?.high).toBeGreaterThan(quiet?.high ?? 0);
    expect(width(unknown)).toBeGreaterThan(width(quiet));
    expect(width(unknown)).toBeLessThan(width(earnings));
  });
});

describe('quantilePrice', () => {
  const range = expectedRange(YEAR, 'KR', true);
  if (range === null) throw new Error('no range');

  it('ends the chart cone on the card bands and starts it at the close', () => {
    for (const band of range.bands) {
      expect(quantilePrice(range, (1 - band.level) / 2, 1)).toBe(band.low);
      expect(quantilePrice(range, (1 + band.level) / 2, 1)).toBe(band.high);
    }
    expect(quantilePrice(range, 0.99, 0)).toBe(range.close);
  });

  it('widens with the square root of time', () => {
    const log = (fraction: number) => Math.log(quantilePrice(range, 0.9, fraction) / range.close);
    expect(log(0.25)).toBeCloseTo(log(1) / 2);
  });
});

describe('chanceAbove', () => {
  const range = expectedRange(YEAR, 'US', false);
  if (range === null) throw new Error('no range');

  it('agrees with the bands it was built from', () => {
    expect(chanceAbove(range, range.high)).toBeCloseTo(0.1, 3);
    expect(chanceAbove(range, range.low)).toBeCloseTo(0.9, 3);
    expect(chanceAbove(range, range.close * Math.exp(range.sigma * range.shape.median))).toBeCloseTo(0.5, 3);
  });

  it('falls as the price rises and stops at 1% and 99%', () => {
    const prices = [0.02, 0.9, 1, 1.1, 50].map((m) => chanceAbove(range, range.close * m));
    for (let i = 1; i < prices.length; i++) expect(prices[i]).toBeLessThan(prices[i - 1] ?? 0);
    expect(prices[0]).toBeCloseTo(0.99, 9);
    expect(prices[4]).toBeCloseTo(0.01, 9);
  });

  it('gives the typical move from the shape mean |z|', () => {
    expect(typicalMove(range)).toBeCloseTo(Math.exp(range.sigma * 0.782) - 1);
  });
});

describe('addSessions', () => {
  it('skips weekends and the market holidays', () => {
    // 2026-12-24 (Thu) + 1 KRX session: 12-25 is a holiday, then the weekend.
    expect(addSessions('2026-12-24', 1, 'KR')).toBe('2026-12-28');
    // NYSE: 11-26 Thanksgiving closed.
    expect(addSessions('2026-11-25', 1, 'US')).toBe('2026-11-27');
    // 11-20 (Fri) + 21 NYSE sessions, Thanksgiving skipped.
    expect(addSessions('2026-11-20', 21, 'US')).toBe('2026-12-22');
  });
});
