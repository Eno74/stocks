import { describe, expect, it } from 'vitest';
import type { StockDisclosure } from './model.ts';
import { barIndexOf, chartMarks, DEFAULT_DISCLOSURE_KINDS, disclosureWhen, marksByBar, periodReaching } from './disclosures.ts';

function item(over: Partial<StockDisclosure>): StockDisclosure {
  return {
    id: '1', date: '2026-11-20', at: null, kind: 'earnings', title: '실적', form: '', url: null, estimated: false,
    timing: null, source: 'dart', important: false, ...over,
  };
}

describe('barIndexOf', () => {
  // Weekly bars dated by their first trading day.
  const weeks = ['2026-11-02', '2026-11-09', '2026-11-16'];

  it('finds the bar a date falls in', () => {
    expect(barIndexOf(weeks, '2026-11-02')).toBe(0);
    expect(barIndexOf(weeks, '2026-11-13')).toBe(1);
    // A weekend filing after the newest bar's start still belongs to it.
    expect(barIndexOf(weeks, '2026-11-22')).toBe(2);
  });

  it('is -1 before the first bar', () => {
    expect(barIndexOf(weeks, '2026-11-01')).toBe(-1);
    expect(barIndexOf([], '2026-11-01')).toBe(-1);
  });
});

describe('periodReaching', () => {
  it('picks the shortest period whose bars reach the date', () => {
    expect(periodReaching('2026-11-27', '2026-11-10')).toBe('1M');
    expect(periodReaching('2026-11-27', '2026-08-01')).toBe('6M');
    expect(periodReaching('2026-11-27', '2024-06-01')).toBe('3Y');
    expect(periodReaching('2026-11-27', '2022-01-01')).toBeNull();
  });
});

describe('chartMarks', () => {
  it('keeps past filings of the shown kinds only', () => {
    const items = [
      item({ id: 'a', date: '2026-12-20', estimated: true }),
      item({ id: 'b', kind: 'ownership' }),
      item({ id: 'c', kind: 'periodic', title: '분기보고서', date: '2026-11-14' }),
    ];
    expect(chartMarks(items, DEFAULT_DISCLOSURE_KINDS, '2026-11-29').map((d) => d.id)).toEqual(['c']);
  });
});

describe('marksByBar', () => {
  const weeks = ['2026-11-02', '2026-11-09', '2026-11-16'];

  it('groups filings under the bar they fall in, results first, and drops those before the first bar', () => {
    const items = [
      item({ id: 'old', date: '2026-10-30' }),
      item({ id: 'report', kind: 'current', date: '2026-11-10' }),
      item({ id: 'results', kind: 'earnings', date: '2026-11-12' }),
      item({ id: 'quarter', kind: 'periodic', date: '2026-11-03' }),
    ];
    const byBar = marksByBar(weeks, items);
    expect([...byBar.keys()].sort()).toEqual([0, 1]);
    expect(byBar.get(0)?.map((d) => d.id)).toEqual(['quarter']);
    expect(byBar.get(1)?.map((d) => d.id)).toEqual(['results', 'report']);
  });
});

describe('disclosureWhen', () => {
  it('shows the date alone without a time', () => {
    expect(disclosureWhen(item({}))).toBe('2026.11.20');
  });

  it('shows an EDGAR acceptance time in New York time', () => {
    // 21:30 UTC in November is 16:30 in New York, after the close.
    expect(disclosureWhen(item({ date: '2026-11-02', at: '2026-11-02T21:30:23Z', source: 'edgar' }))).toBe('2026.11.02 16:30 (뉴욕)');
  });
});
