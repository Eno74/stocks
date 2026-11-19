import { describe, expect, it } from 'vitest';
import type { StockCandle } from './model.ts';
import {
  atr,
  cloudPosition,
  expectedRange,
  fiftyTwoWeekRange,
  ichimoku,
  isMaAligned,
  movingAverage,
  volumeRatio,
} from './stockIndicators.ts';

const START = Date.parse('2025-01-01T00:00:00Z');

/** Daily candles from 2025-01-01 with the given closes; high/low one above/below the close. */
function series(closes: readonly number[], volume: (i: number) => number = () => 100): StockCandle[] {
  return closes.map((close, i) => ({
    date: new Date(START + i * 86_400_000).toISOString().slice(0, 10),
    open: close,
    high: close + 1,
    low: close - 1,
    close,
    volume: volume(i),
  }));
}

const rising = (n: number) => series(Array.from({ length: n }, (_, i) => 100 + i));
const falling = (n: number) => series(Array.from({ length: n }, (_, i) => 1000 - i));

describe('movingAverage', () => {
  it('is null until the window fills, then averages closes', () => {
    expect(movingAverage(series([1, 2, 3, 4]), 3)).toEqual([null, null, 2, 3]);
  });

  it('is all null with fewer candles than the period', () => {
    expect(movingAverage(series([1, 2]), 5)).toEqual([null, null]);
  });
});

describe('isMaAligned', () => {
  it('is null without enough candles for the longest average', () => {
    expect(isMaAligned(rising(59))).toBeNull();
  });

  it('is true for a steady rise and false for a steady fall', () => {
    expect(isMaAligned(rising(60))).toBe(true);
    expect(isMaAligned(falling(60))).toBe(false);
  });
});

describe('atr', () => {
  it('is null with period candles or fewer', () => {
    expect(atr(rising(14), 14)).toBeNull();
  });

  it('uses the gap to the previous close when it exceeds the bar range', () => {
    // Each bar spans 2, but closes move by 10, so every true range is 11.
    const candles = series(Array.from({ length: 20 }, (_, i) => 100 + i * 10));
    expect(atr(candles, 14)).toBeCloseTo(11);
  });
});

describe('expectedRange', () => {
  it('is null without sessions + 1 closes', () => {
    expect(expectedRange(rising(60), 60)).toBeNull();
  });

  it('collapses to the close when returns do not vary', () => {
    const flat = series(Array.from({ length: 61 }, () => 50));
    expect(expectedRange(flat, 60)).toEqual({ close: 50, low: 50, high: 50, sigma: 0 });
  });

  it('scales the daily stdev by sqrt(horizon) around the last close', () => {
    // Alternating ±10% moves: log returns are ±ln(1.1), sample stdev known in closed form.
    const closes = [100];
    for (let i = 0; i < 4; i++) closes.push((closes[i] ?? 0) * (i % 2 === 0 ? 1.1 : 1 / 1.1));
    const range = expectedRange(series(closes), 4, 9);
    const r = Math.log(1.1);
    const sigma = Math.sqrt(4 * r * r / 3) * 3;
    expect(range?.sigma).toBeCloseTo(sigma);
    expect(range?.low).toBeCloseTo(100 * Math.exp(-sigma));
    expect(range?.high).toBeCloseTo(100 * Math.exp(sigma));
  });
});

describe('ichimoku', () => {
  it('leaves the leading spans empty for the first 26 + 51 candles', () => {
    const { spanA, spanB } = ichimoku(rising(78));
    expect(spanA[76]).not.toBeNull();
    expect(spanB[76]).toBeNull();
    expect(spanB[77]).not.toBeNull();
  });

  it('places a steady rise above the cloud and a steady fall below it', () => {
    expect(cloudPosition(rising(100))).toBe('above');
    expect(cloudPosition(falling(100))).toBe('below');
  });

  it('is null before the slow span exists', () => {
    expect(cloudPosition(rising(77))).toBeNull();
    expect(cloudPosition([])).toBeNull();
  });
});

describe('fiftyTwoWeekRange', () => {
  it('is null when history is shorter than a year', () => {
    expect(fiftyTwoWeekRange(rising(300))).toBeNull();
    expect(fiftyTwoWeekRange([])).toBeNull();
  });

  it('keeps only the last 365 days', () => {
    // 400 days rising from 100: the window covers closes 135..499.
    expect(fiftyTwoWeekRange(rising(400))).toEqual({ low: 134, high: 500 });
  });
});

describe('volumeRatio', () => {
  it('is null without period + 1 candles', () => {
    expect(volumeRatio(rising(20), 20)).toBeNull();
  });

  it('compares the last volume with the average before it', () => {
    const candles = series(Array.from({ length: 21 }, () => 10), (i) => (i === 20 ? 150 : 100));
    expect(volumeRatio(candles, 20)).toBe(150);
  });
});
