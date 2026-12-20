import { describe, expect, it } from 'vitest';
import type { StockCandle } from './model.ts';
import {
  atr,
  cloudPosition,
  fiftyTwoWeekRange,
  ichimoku,
  isMaAligned,
  movingAverage,
  rsi,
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

describe('rsi', () => {
  it('starts once period + 1 closes exist and smooths gains and losses the Wilder way', () => {
    // Moves +1, −1, +1: the first window averages 0.5 each way (50), the next keeps half of it and adds
    // the new gain: gain 0.75, loss 0.25, RS 3.
    expect(rsi(series([1, 2, 1, 2]), 2)).toEqual([null, null, 50, 75]);
  });

  it('is 100 for only gains, 0 for only losses and 50 for no move', () => {
    expect(rsi(rising(20)).at(-1)).toBe(100);
    expect(rsi(falling(20)).at(-1)).toBe(0);
    expect(rsi(series(Array.from({ length: 20 }, () => 5))).at(-1)).toBe(50);
  });

  it('is all null without period + 1 candles', () => {
    expect(rsi(rising(14))).toEqual(new Array(14).fill(null));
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
    expect(fiftyTwoWeekRange(rising(400))).toEqual({ low: 134, high: 500, lowDate: '2025-02-05', highDate: '2026-02-04' });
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
