import { afterEach, describe, expect, it, vi } from 'vitest';
import { getStockFundamentals } from '../lib/api.ts';
import { formatMarketCap, fundamentalCell, fundamentalsNote } from './fundamentals.ts';
import type { FundamentalsSnapshot, StockFundamentals } from '../lib/model.ts';

const snapshot: FundamentalsSnapshot = {
  date: '2026-11-23', currency: 'KRW', price: 70000, shares: 1000, marketCap: 70_000_000, eps: -500, bps: 20000, dps: 1400,
  per: null, pbr: 3.5, dividendYield: 2, roe: -2.5, foreignRate: null, period: '2025', quoteSource: 'kis',
  statementSource: 'dart', missing: { per: 'deficit', foreignRate: 'no-data' },
};

function answer(latest: FundamentalsSnapshot | null, over: Partial<StockFundamentals> = {}): StockFundamentals {
  return { symbol: '005930', currency: 'KRW', configured: true, tracked: true, latest, ...over };
}

afterEach(() => vi.unstubAllGlobals());

describe('fundamentals', () => {
  it('formats market caps in 조·억 and T·B·M', () => {
    expect(formatMarketCap(1_057_591_800_187_200, 'KRW')).toBe('1,057.6조원');
    expect(formatMarketCap(863_500_000_000, 'KRW')).toBe('8,635억원');
    expect(formatMarketCap(4_978_150_432_000, 'USD')).toBe('$4.98T');
    expect(formatMarketCap(417_241_281_000, 'USD')).toBe('$417.2B');
    expect(formatMarketCap(950_000_000, 'USD')).toBe('$950.0M');
  });

  it('shows figures, and N/A with the reason of a missing one', () => {
    const data = answer(snapshot);
    expect(fundamentalCell(data, 'pbr')).toEqual({ text: '3.50배', reason: null });
    expect(fundamentalCell(data, 'dividendYield')).toEqual({ text: '2.00%', reason: null });
    expect(fundamentalCell(data, 'per')).toEqual({ text: 'N/A', reason: '적자' });
    expect(fundamentalCell(data, 'foreignRate')).toEqual({ text: 'N/A', reason: '자료 없음' });
    expect(fundamentalCell(null, 'per')).toEqual({ text: '…', reason: null });
  });

  it('says why there is no snapshot yet', () => {
    expect(fundamentalCell(answer(null, { configured: false }), 'per').reason).toBe('한국투자증권 미설정');
    expect(fundamentalCell(answer(null, { tracked: false }), 'per').reason).toBe('관심·보유 종목만 수집');
    expect(fundamentalCell(answer(null), 'per').reason).toBe('수집 대기');
  });

  it('names the sources', () => {
    expect(fundamentalsNote(snapshot)).toBe('11/23 수집 · 시세 한국투자증권 · 재무 DART 2025 사업보고서');
    expect(fundamentalsNote({ ...snapshot, currency: 'USD', period: null, statementSource: 'kis' }))
      .toBe('11/23 수집 · 시세 한국투자증권 · 재무 한국투자증권 · 배당 최근 1년');
    expect(fundamentalsNote({ ...snapshot, period: null })).toBe('11/23 수집 · 시세 한국투자증권');
  });

  it('reads the API answer and rejects a null figure without a known reason', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...answer(snapshot), extra: 1 })));
    expect(await getStockFundamentals('005930')).toEqual(answer(snapshot));
    const bad = { ...snapshot, missing: { per: 'deficit', foreignRate: 'secret' } };
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...answer(snapshot), latest: bad })));
    await expect(getStockFundamentals('005930')).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
  });
});
