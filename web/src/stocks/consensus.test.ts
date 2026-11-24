import { describe, expect, it } from 'vitest';
import { changeText, epsChange, targetGap } from './consensus.ts';
import type { ConsensusPoint } from '../lib/model.ts';

const history: ConsensusPoint[] = [
  { date: '2026-08-20', value: 4000 },
  { date: '2026-10-21', value: 5000 },
  { date: '2026-10-22', value: 5200 },
  { date: '2026-11-21', value: 5460 },
];

describe('consensus helpers', () => {
  it('measures the target gap against the current price', () => {
    expect(targetGap(90_000, 75_000)).toBeCloseTo(20);
    expect(targetGap(60_000, 75_000)).toBeCloseTo(-20);
    expect(targetGap(null, 75_000)).toBeNull();
    expect(targetGap(90_000, null)).toBeNull();
  });

  it('compares EPS with the newest estimate at least the span before the latest', () => {
    // 30 days before 11-21 is 10-22: that day's estimate is the base, not the one after it.
    expect(epsChange(history, 30)).toBeCloseTo(5);
    expect(epsChange(history, 90)).toBeCloseTo(36.5);
    // Nothing stored 120 days back yet.
    expect(epsChange(history, 120)).toBeNull();
    expect(epsChange([], 30)).toBeNull();
  });

  it('counts a move from a loss by the size of the loss', () => {
    expect(epsChange([{ date: '2026-10-01', value: -100 }, { date: '2026-11-01', value: -50 }], 30)).toBeCloseTo(50);
    expect(epsChange([{ date: '2026-10-01', value: 0 }, { date: '2026-11-01', value: 10 }], 30)).toBeNull();
  });

  it('describes changes with labels and prices', () => {
    expect(changeText({ date: '2026-11-21', broker: 'B증권', direction: 'up', field: 'target', from: 90_000, to: 100_000 }, 'KRW'))
      .toBe('B증권 목표주가 90,000원 → 100,000원');
    expect(changeText({ date: '2026-11-21', broker: null, direction: 'down', field: 'opinion', from: 'buy', to: 'hold' }, 'USD'))
      .toBe('컨센서스 투자의견 매수 → 중립');
  });
});
