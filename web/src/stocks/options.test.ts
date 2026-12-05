import { describe, expect, it } from 'vitest';
import type { OptionSnapshot } from './model.ts';
import { dailyMove, daysBetween, MONTH_SESSIONS, moveRangeText, summarizeOptions, volPointsText, volText } from './options.ts';

function snap(i: number, iv: number, skew: number | null = 0.03): OptionSnapshot {
  const date = new Date(Date.UTC(2026, 0, 1 + i)).toISOString().slice(0, 10);
  return { date, price: 100, iv, skew, earningsDate: null, earningsEstimated: false, move: null, moveExpiry: null };
}

describe('option metrics text', () => {
  it('writes volatility in percent and its changes in points', () => {
    expect(volText(0.3124)).toBe('31.2%');
    expect(volPointsText(0.042)).toBe('+4.2%p');
    expect(volPointsText(-0.0151)).toBe('−1.5%p');
    expect(volPointsText(0.0004)).toBe('0.0%p');
    expect(volPointsText(null)).toBe('—');
    expect(moveRangeText(0.0634)).toBe('±6.3%');
  });

  it('turns an annual volatility into a session move and counts calendar days', () => {
    expect(dailyMove(Math.sqrt(252) * 0.02)).toBeCloseTo(0.02, 12);
    expect(daysBetween('2026-12-30', '2027-01-04')).toBe(5);
  });
});

describe('summarizeOptions', () => {
  it('has nothing to say without snapshots', () => {
    expect(summarizeOptions([])).toBeNull();
  });

  it('compares the newest day with a month before and places it in the stored range', () => {
    const days = Array.from({ length: 40 }, (_, i) => snap(i, 0.2 + i * 0.005));
    const s = summarizeOptions(days);
    expect(s?.last.iv).toBeCloseTo(0.395, 12);
    expect(s?.ivChange).toBeCloseTo(MONTH_SESSIONS * 0.005, 12);
    expect(s?.skewChange).toBeCloseTo(0, 12);
    expect(s?.ivRank).toBe(1);
    expect(s?.ivLow).toBeCloseTo(0.2, 12);
    expect(s?.days).toBe(40);
  });

  it('leaves out what too few days or a missing skew cannot tell', () => {
    const few = summarizeOptions(Array.from({ length: 10 }, (_, i) => snap(i, 0.3 - i * 0.01)));
    expect(few?.ivChange).toBeNull();
    expect(few?.ivRank).toBeNull();
    const flat = Array.from({ length: 30 }, (_, i) => snap(i, 0.3, i === 29 ? null : 0.02));
    const s = summarizeOptions(flat);
    expect(s?.ivRank).toBeNull();
    expect(s?.ivChange).toBe(0);
    expect(s?.skewChange).toBeNull();
  });
});
