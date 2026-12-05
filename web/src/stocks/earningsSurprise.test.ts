import { describe, expect, it } from 'vitest';
import { beatText, epsText, quarterLabel, surpriseText } from './earningsSurprise.ts';

describe('earnings surprise text', () => {
  it('writes EPS in dollars and surprises in percent', () => {
    expect(epsText(1.234)).toBe('$1.23');
    expect(epsText(-0.05)).toBe('−$0.05');
    expect(epsText(null)).toBe('—');
    expect(surpriseText(0.045)).toBe('+4.50%');
    expect(surpriseText(-0.1)).toBe('−10.00%');
    expect(surpriseText(0)).toBe('0.00%');
    expect(surpriseText(null)).toBe('—');
  });

  it('names a quarter by the month it ends', () => {
    expect(quarterLabel('2026-03-28')).toBe('2026.03');
  });

  it('counts beats and misses of the counted quarters', () => {
    expect(beatText({ basis: 'gaap', count: 8, beat: 5, miss: 2, mean: 0.01, median: 0.02 })).toBe('상회 5 · 하회 2 / 8');
    expect(beatText({ basis: 'adjusted', count: 0, beat: 0, miss: 0, mean: null, median: null })).toBe('—');
  });
});
