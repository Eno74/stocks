import { describe, expect, it } from 'vitest';
import { dailyChange, monthlyChange, sourceNote, statusOf } from './sentiment.ts';

describe('sentiment helpers', () => {
  it('compares a monthly index with the same day months earlier, across a year end', () => {
    const history = [
      { date: '2025-10-01', value: 100 },
      { date: '2025-12-01', value: 110 },
      { date: '2026-09-01', value: 190 },
      { date: '2026-10-01', value: 200 },
    ];
    expect(monthlyChange(history, 1)).toBeCloseTo(5.263, 3);
    expect(monthlyChange(history, 12)).toBeCloseTo(100);
    // November 2025 is not stored.
    expect(monthlyChange(history, 11)).toBeNull();
    expect(monthlyChange([{ date: '2025-12-01', value: 0 }, { date: '2026-01-01', value: 120 }], 1)).toBeNull();
    expect(monthlyChange([], 1)).toBeNull();
  });

  it('measures a daily change against the previous stored point', () => {
    expect(dailyChange([{ date: '2026-11-19', value: 53.93 }, { date: '2026-11-20', value: 53.18 }])).toBeCloseTo(-0.75);
    expect(dailyChange([{ date: '2026-11-20', value: 53.18 }])).toBeNull();
  });

  it('names a data.go.kr dataset waiting for approval and treats a missing source as pending', () => {
    expect(sourceNote('unregistered')).toBe('신청 대기');
    expect(sourceNote('ok')).toBeNull();
    expect(statusOf({ sources: [], indicators: [] }, 'kis')).toBe('pending');
  });
});
