import { describe, expect, it } from 'vitest';
import type { EarningsReaction } from './model.ts';
import { anyMeasured, countText, excessText, moveText, releaseTiming } from './earningsReaction.ts';

function release(over: Partial<EarningsReaction>): EarningsReaction {
  return { date: '2026-10-30', timing: null, source: 'dart', base: null, prices: null, moves: [null, null, null], ...over };
}

describe('earnings reaction text', () => {
  it('writes moves in percent and excess in percentage points', () => {
    expect(moveText(0.0123)).toBe('+1.23%');
    expect(moveText(-0.05)).toBe('-5.00%');
    expect(moveText(null)).toBe('—');
    expect(excessText(0.012)).toBe('+1.20%p');
    expect(excessText(-0.0004)).toBe('-0.04%p');
    expect(excessText(0.00001)).toBe('0.00%p');
    expect(excessText(null)).toBe('—');
  });

  it('counts out of the measured releases', () => {
    expect(countText(3, 8)).toBe('3/8');
    expect(countText(0, 0)).toBe('—');
  });

  it('tells the release time EDGAR gives, and that DART gives none', () => {
    expect(releaseTiming(release({ source: 'edgar', timing: 'post' }))).toBe('장 마감 후');
    expect(releaseTiming(release({ source: 'edgar', timing: 'pre' }))).toBe('장 시작 전');
    expect(releaseTiming(release({ source: 'edgar' }))).toBe('장중');
    expect(releaseTiming(release({ source: 'dart' }))).toBe('시각 모름');
  });

  it('knows when no release could be measured', () => {
    expect(anyMeasured([release({}), release({ base: '2026-10-29' })])).toBe(false);
    const move = { date: '2026-10-30', change: 0.01, index: null, excess: null };
    expect(anyMeasured([release({}), release({ base: '2026-10-29', moves: [move, null, null] })])).toBe(true);
  });
});
