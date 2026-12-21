import { afterEach, describe, expect, it, vi } from 'vitest';
import { getStockFlows } from './api.ts';
import { changeRate, foreignChange, formatFlowAmount, formatShares } from './flows.ts';
import type { StockFlows } from './model.ts';

const flows: StockFlows = {
  symbol: '005930', configured: true, covered: true, tracked: true, creditConfigured: true,
  investors: [{
    days: 5, from: '2026-11-14', to: '2026-11-20', individual: 1e11, foreign: -4.264e11, institution: 3e11, tradedValue: 1e13,
    institutions: { pension: 1e11, financialInvestment: 1e11, trust: 5e10, privateEquity: 2e10, insurance: 1e10, bank: 1e10, otherFinancial: 1e10 },
  }],
  shortSales: [{ days: 5, from: '2026-11-14', to: '2026-11-20', volume: 1e7, shortVolume: 3e5, share: 3 }],
  lending: { date: '2026-11-20', balance: 84_339_101, value: 1.5e13, change5d: 180_180, change20d: null },
  margin: { date: '2026-11-20', balance: 2_513_400, rate: 0.42, change5d: -1200, change20d: null },
  shortPosition: { date: '2026-11-18', balance: 2_104_938, value: 3.66e11, rate: 0.04, change5d: 5000, change20d: -12000 },
  foreignRates: [{ date: '2026-10-20', rate: 30.1 }, { date: '2026-11-21', rate: 31.5 }],
};

afterEach(() => vi.unstubAllGlobals());

describe('flows', () => {
  it('formats signed amounts in 조·억 and shares in 만', () => {
    expect(formatFlowAmount(1.234e12)).toBe('+1.23조');
    expect(formatFlowAmount(-4.264e11)).toBe('−4,264억');
    expect(formatFlowAmount(3.5e8)).toBe('+3.50억');
    expect(formatFlowAmount(-1e6)).toBe('0원');
    expect(formatShares(84_339_101)).toBe('8,434만 주');
    expect(formatShares(180_180, true)).toBe('+18만 주');
    expect(formatShares(-300, true)).toBe('−300주');
    expect(formatShares(0, true)).toBe('0주');
  });

  it('turns a balance change into a rate against the earlier balance', () => {
    expect(changeRate(110, 10)).toBeCloseTo(10);
    expect(changeRate(110, null)).toBeNull();
    expect(changeRate(10, 10)).toBeNull();
  });

  it('measures foreign ownership against the newest day at least that many days back', () => {
    const rates = [
      { date: '2026-08-20', rate: 30 },
      { date: '2026-10-21', rate: 31 },
      { date: '2026-10-23', rate: 31.4 },
      { date: '2026-11-21', rate: 32.5 },
    ];
    // 30 days before 11-21 is 10-22: the 10-21 day counts, the 10-23 one is too recent.
    expect(foreignChange(rates, 30)).toBeCloseTo(1.5);
    expect(foreignChange(rates, 90)).toBeCloseTo(2.5);
    expect(foreignChange(rates, 120)).toBeNull();
    expect(foreignChange([], 30)).toBeNull();
  });

  it('reads the API answer and rejects a malformed window', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...flows, extra: 1 })));
    expect(await getStockFlows('005930')).toEqual(flows);
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...flows, shortSales: [{ ...flows.shortSales[0], share: '3' }] })));
    await expect(getStockFlows('005930')).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...flows, foreignRates: undefined })));
    await expect(getStockFlows('005930')).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
    // A window without the kinds of institutions is fine; one with half of them is not.
    const noKinds = { ...flows, investors: [{ ...flows.investors[0], institutions: null }], margin: null, shortPosition: null };
    vi.stubGlobal('fetch', vi.fn(async () => Response.json(noKinds)));
    expect(await getStockFlows('005930')).toEqual(noKinds);
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...flows, investors: [{ ...flows.investors[0], institutions: { pension: 1 } }] })));
    await expect(getStockFlows('005930')).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...flows, shortPosition: { ...flows.shortPosition, rate: '0.04' } })));
    await expect(getStockFlows('005930')).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
  });
});
