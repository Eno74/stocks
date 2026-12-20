import { describe, expect, it } from 'vitest';
import type { StockCandle } from './model.ts';
import { crossLabel, thinTicks, timeTicks } from './chartTime.ts';

function bar(date: string, at?: string): StockCandle {
  return { date, ...(at === undefined ? {} : { at }), open: 1, high: 1, low: 1, close: 1, volume: 1 };
}

describe('timeTicks', () => {
  it('marks month starts of day bars and a new year as the major tick', () => {
    const days = ['2026-11-27', '2026-11-30', '2026-12-01', '2026-12-31', '2027-01-04', '2027-01-05'].map((d) => bar(d));
    expect(timeTicks(days, 'day')).toEqual([
      { index: 2, label: '12월', major: false },
      { index: 4, label: '2027년', major: true },
    ]);
  });

  it('marks only quarters and years for month bars', () => {
    const months = ['2026-01-02', '2026-02-02', '2026-03-02', '2026-04-01', '2026-05-04'].map((d) => bar(d));
    expect(timeTicks(months, 'month')).toEqual([{ index: 3, label: '4월', major: false }]);
  });

  it('marks trading dates and local hours for minute bars', () => {
    // Built from local times so the hours do not depend on the machine's zone.
    const at = (d: number, h: number, m: number) => new Date(2026, 11, d, h, m).toISOString();
    const minutes = [
      bar('2026-12-17', at(17, 15, 15)),
      bar('2026-12-18', at(18, 9, 0)),
      bar('2026-12-18', at(18, 9, 55)),
      bar('2026-12-18', at(18, 10, 0)),
    ];
    expect(timeTicks(minutes, '5m')).toEqual([
      { index: 1, label: '12.18', major: true },
      { index: 3, label: '10시', major: false },
    ]);
  });
});

describe('thinTicks', () => {
  it('keeps major ticks first and drops minor ones that would touch them', () => {
    const ticks = [
      { index: 0, label: '12월', major: false },
      { index: 2, label: '2027년', major: true },
      { index: 6, label: '2월', major: false },
    ];
    expect(thinTicks(ticks, (i) => i * 10, 30).map((t) => t.label)).toEqual(['2027년', '2월']);
  });
});

describe('crossLabel', () => {
  it('names the weekday of a day bar and the start of a week or month bar', () => {
    expect(crossLabel(bar('2026-12-18'), 'day', false)).toBe('12.18 금');
    expect(crossLabel(bar('2026-12-14'), 'week', false)).toBe('26.12.14');
    expect(crossLabel(bar('2026-12-01'), 'month', false)).toBe('2026.12');
  });
});
