import { afterEach, describe, expect, it, vi } from 'vitest';
import { getMarketFlows } from './api.ts';
import { changeOver, provisionalAt, rateOver, seriesOf, sumLast } from './marketFlows.ts';
import type { MarketFlows, MarketFlowSeries } from './model.ts';

const points = (...values: number[]) => values.map((value, i) => ({ date: `2026-12-${String(10 + i).padStart(2, '0')}`, value }));

const flows: MarketFlows = {
  sources: [{ id: 'toss', status: 'ok', updatedAt: '2026-12-18T09:40:00Z' }, { id: 'kofia', status: 'unregistered', updatedAt: null }],
  series: [
    { id: 'foreigner', market: 'KOSPI', symbol: null, name: null, source: 'toss', updatedAt: '2026-12-18T09:40:00Z', history: points(1, 2, 3) },
    { id: 'foreigner', market: 'KOSDAQ', symbol: null, name: null, source: 'toss', updatedAt: null, history: [] },
    { id: 'etfFlow', market: '', symbol: '0DTF01', name: '가람 미국대형주', source: 'kis', updatedAt: null, history: points(5) },
  ],
};

afterEach(() => vi.unstubAllGlobals());

describe('market flows', () => {
  it('sums and compares the newest points, and gives nothing without enough of them', () => {
    const h = points(10, -4, 6, 8);
    expect(sumLast(h, 1)).toBe(8);
    expect(sumLast(h, 3)).toBe(10);
    expect(sumLast(h, 5)).toBeNull();
    expect(changeOver(h, 3)).toBe(-2);
    expect(changeOver(h, 4)).toBeNull();
    expect(rateOver(h, 3)).toBeCloseTo(-20);
    expect(rateOver(points(0, 5), 1)).toBeNull();
  });

  it('finds a series by market and ETF symbol', () => {
    expect(seriesOf(flows, 'foreigner', 'KOSDAQ')?.history).toEqual([]);
    expect(seriesOf(flows, 'etfFlow', '', '0DTF01')?.name).toBe('가람 미국대형주');
    expect(seriesOf(flows, 'etfFlow')).toBeNull();
  });

  it('marks the day stored during the session as provisional and the evening one as final', () => {
    const at = (updatedAt: string, date = '2026-12-18'): MarketFlowSeries =>
      ({ id: 'foreigner', market: 'KOSPI', symbol: null, name: null, source: 'toss', updatedAt, history: [{ date, value: 1 }] });
    expect(provisionalAt(at('2026-12-18T01:35:00Z'))).toBe('10:35');
    // 18:40 Seoul: the final figure.
    expect(provisionalAt(at('2026-12-18T09:40:00Z'))).toBeNull();
    // Yesterday's point refreshed today is final.
    expect(provisionalAt(at('2026-12-18T01:35:00Z', '2026-12-17'))).toBeNull();
    expect(provisionalAt(null)).toBeNull();
  });

  it('reads the API answer and rejects an unknown series or source', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...flows, extra: 1 })));
    expect(await getMarketFlows()).toEqual(flows);
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...flows, series: [{ ...flows.series[0], id: 'margin' }] })));
    await expect(getMarketFlows()).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...flows, series: [{ ...flows.series[0], market: 'NYSE' }] })));
    await expect(getMarketFlows()).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...flows, sources: [{ id: 'ecos', status: 'ok', updatedAt: null }] })));
    await expect(getMarketFlows()).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
  });
});
