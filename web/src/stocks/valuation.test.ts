import { describe, expect, it } from 'vitest';
import type { StockValuation, ValuationBand, ValuationMetric } from './model.ts';
import { barRange, missingText, multipleText, rankText, rankTone, trendSegments, windowSeries } from './valuation.ts';

const band = (p: Partial<ValuationBand>): ValuationBand => ({
  years: 5, from: '2021-12-06', days: 1200, p10: 10, p25: 14, p50: 18, p75: 22, p90: 30, rank: 0.4, ...p,
});

describe('valuation band text', () => {
  it('writes multiples to one decimal below 100', () => {
    expect(multipleText(18.345)).toBe('18.3배');
    expect(multipleText(142.6)).toBe('143배');
    expect(multipleText(null)).toBe('—');
  });

  it('places the current value from the nearer end', () => {
    expect(rankText(0.23)).toBe('하위 23%');
    expect(rankText(0.5)).toBe('하위 50%');
    expect(rankText(0.92)).toBe('상위 8%');
    expect(rankText(null)).toBe('—');
    expect([rankTone(0.1), rankTone(0.5), rankTone(0.85), rankTone(null)]).toEqual(['low', 'mid', 'high', 'mid']);
  });

  it('names why a multiple is missing', () => {
    const m = (id: ValuationMetric['id'], missing: ValuationMetric['missing']): ValuationMetric => ({ id, current: null, missing, bands: [] });
    expect(missingText(m('per', 'deficit'))).toBe('적자');
    expect(missingText(m('evEbitda', 'deficit'))).toBe('EBITDA 적자');
    expect(missingText(m('pbr', 'impaired'))).toBe('자본잠식');
    expect(missingText(m('psr', 'no-data'))).toBe('재무 자료 없음');
  });
});

describe('valuation band drawing', () => {
  it('spans the outer band and the current value with a margin, not below zero', () => {
    const range = barRange(band({}), 20);
    expect(range?.lo).toBeCloseTo(8.4);
    expect(range?.hi).toBeCloseTo(31.6);
    const wide = barRange(band({}), 50);
    expect(wide?.hi).toBeGreaterThan(50);
    expect(barRange(band({ p10: 0.5 }), 40)?.lo).toBe(0);
    expect(barRange(band({ p10: null, p90: null }), 20)).toBeNull();
  });

  it('keeps the months within the window that have the multiple', () => {
    const data = {
      date: '2026-12-04',
      series: [
        { date: '2021-11-30', per: 9, pbr: 1, psr: 1, evEbitda: 5 },
        { date: '2021-12-31', per: 10, pbr: 1, psr: 1, evEbitda: null },
        { date: '2026-11-30', per: 12, pbr: 1, psr: 1, evEbitda: 6 },
        { date: '2026-12-04', per: 13, pbr: 1, psr: 1, evEbitda: 7 },
      ],
    } as StockValuation;
    expect(windowSeries(data, 'per', 5).map((p) => p.value)).toEqual([10, 12, 13]);
    expect(windowSeries(data, 'evEbitda', 5).map((p) => p.date)).toEqual(['2026-11-30', '2026-12-04']);
    expect(windowSeries({ ...data, date: null }, 'per', 5)).toEqual([]);
  });

  it('breaks the line where months are missing', () => {
    const months = ['2023-01-31', '2023-02-28', '2023-03-31', '2023-09-29', '2023-10-31', '2024-03-29'].map((date) => ({ date }));
    expect(trendSegments(months).map((run) => run.map((p) => p.date.slice(0, 7)))).toEqual([
      ['2023-01', '2023-02', '2023-03'],
      ['2023-09', '2023-10'],
      ['2024-03'],
    ]);
    expect(trendSegments([])).toEqual([]);
  });
});
