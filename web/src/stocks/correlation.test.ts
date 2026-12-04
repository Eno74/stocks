import { describe, expect, it } from 'vitest';
import type { StockCorrelation } from './model.ts';
import { correlationPairs, correlationShade, correlationText, effectiveText, extremePairs, shareText } from './correlation.ts';

function correlation(matrix: (number | null)[][]): StockCorrelation {
  const symbols = ['A1', 'B1', 'C1', 'D1'].slice(0, matrix.length);
  return {
    window: '6m', from: '2026-06-01', to: '2026-12-01', minReturns: 20,
    symbols: symbols.map((symbol) => ({ symbol, prices: 'yahoo', returns: 120 })),
    matrix, counts: matrix.map((row) => row.map(() => 120)), included: symbols,
    meanCorrelation: null, effectiveCount: null, effectiveBets: null, firstFactor: null,
  };
}

describe('correlation text', () => {
  it('writes correlations, counts and shares', () => {
    expect(correlationText(0.6234)).toBe('0.62');
    expect(correlationText(-0.1)).toBe('−0.10');
    expect(correlationText(-0.001)).toBe('0.00');
    expect(correlationText(null)).toBe('—');
    expect(effectiveText(3.456)).toBe('3.5');
    expect(effectiveText(null)).toBe('—');
    expect(shareText(0.4167)).toBe('42%');
  });

  it('shades by sign and strength, and leaves zero and unmeasured cells plain', () => {
    expect(correlationShade(1)).toBe('color-mix(in srgb, var(--corr-pos) 60%, transparent)');
    expect(correlationShade(-0.5)).toBe('color-mix(in srgb, var(--corr-neg) 30%, transparent)');
    expect(correlationShade(0.004)).toBeUndefined();
    expect(correlationShade(null)).toBeUndefined();
  });
});

describe('correlation pairs', () => {
  const data = correlation([
    [1, 0.8, -0.2, null],
    [0.8, 1, 0.3, 0.5],
    [-0.2, 0.3, 1, 0.1],
    [null, 0.5, 0.1, 1],
  ]);

  it('lists each measured pair once, most correlated first', () => {
    expect(correlationPairs(data).map((p) => `${p.a}-${p.b} ${p.value}`)).toEqual([
      'A1-B1 0.8', 'B1-D1 0.5', 'B1-C1 0.3', 'C1-D1 0.1', 'A1-C1 -0.2',
    ]);
  });

  it('never lists a pair as both most and least correlated', () => {
    const { most, least } = extremePairs(correlationPairs(data), 3);
    expect(most.map((p) => p.value)).toEqual([0.8, 0.5, 0.3]);
    expect(least.map((p) => p.value)).toEqual([-0.2, 0.1]);
    expect(extremePairs(correlationPairs(correlation([[1, 0.4], [0.4, 1]])), 3).least).toEqual([]);
  });
});
