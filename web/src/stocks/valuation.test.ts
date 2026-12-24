import { describe, expect, it } from 'vitest';
import type { FundamentalsSnapshot, StockValuation, ValuationBand, ValuationMetric } from './model.ts';
import { barRange, missingText, multipleRows, multipleText, perDiffers, rankText, rankTone, trendSegments, windowSeries } from './valuation.ts';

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

describe('the value summary', () => {
  const latest = { per: 27.4, pbr: 2.8, period: '2025', statementSource: 'dart', missing: {} } as FundamentalsSnapshot;
  const metric = (id: ValuationMetric['id'], current: number | null, missing: ValuationMetric['missing'] = null): ValuationMetric =>
    ({ id, current, missing, bands: [band({ rank: 0.03 })] });
  const data = (over: Partial<StockValuation>) =>
    ({ tracked: true, status: 'ok', quarters: 44, date: '2026-12-23', metrics: [metric('per', 5.6), metric('pbr', 2.1)], ...over }) as StockValuation;
  const cells = (...args: Parameters<typeof multipleRows>) => multipleRows(...args).map((r) => `${r.label} ${r.basis}: ${r.current} ${r.position}`);

  it('names what each multiple is measured on', () => {
    expect(cells(data({}), false, latest)).toEqual(['PER 최근 4분기: 5.6배 하위 3%', 'PBR 최근 분기 말: 2.1배 하위 3%']);
    // A loss over the four quarters is not the year's multiple.
    expect(cells(data({ metrics: [metric('per', null, 'deficit'), metric('pbr', 2.1)] }), false, latest)[0]).toBe('PER 최근 4분기: 적자 —');
  });

  it('puts no yearly multiple in the four quarters’ place while the statements load', () => {
    const waiting = ['PER 최근 4분기: 받는 중 —', 'PBR 최근 분기 말: 받는 중 —'];
    expect(cells(null, true, latest)).toEqual(waiting);
    expect(cells(data({ status: 'pending', quarters: 0, date: null }), true, latest)).toEqual(waiting);
    // Without filed quarters the yearly ones stand under their own name.
    expect(cells(data({ quarters: 0, date: null }), false, latest)).toEqual(['PER 2025년 실적: 27.4배 —', 'PBR 2025년 말: 2.8배 —']);
    expect(cells(null, false, null)).toEqual(['PER : — —', 'PBR : — —']);
    // A loss says so there too.
    const loss = { ...latest, per: null, missing: { per: 'deficit' } } as FundamentalsSnapshot;
    expect(cells(data({ quarters: 0, date: null }), false, loss)[0]).toBe('PER 2025년 실적: 적자 —');
  });

  it('tells the header’s PER from the table’s only when they are on other earnings', () => {
    const differs = (per: number | null, missing: FundamentalsSnapshot['missing'], current: string) =>
      perDiffers({ id: 'per', label: 'PER', basis: '', current, position: '—' }, { ...latest, per, missing });
    expect(differs(27.4, {}, '5.6배')).toBe(true);
    expect(differs(15.13, {}, '15.1배')).toBe(false);
    expect(differs(142.6, {}, '143배')).toBe(false);
    // The same earnings at the morning's price and at the last close.
    expect(differs(15.03, {}, '15.1배')).toBe(false);
    expect(differs(14, {}, '15.1배')).toBe(true);
    expect(differs(16.4, {}, '재무 자료 없음')).toBe(false);
    expect(differs(16.4, {}, '적자')).toBe(true);
    expect(differs(null, { per: 'deficit' }, '적자')).toBe(false);
    expect(differs(null, { per: 'deficit' }, '12.0배')).toBe(true);
    expect(differs(null, { per: 'no-data' }, '12.0배')).toBe(false);
    expect(perDiffers(undefined, latest)).toBe(false);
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
