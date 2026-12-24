import { afterEach, describe, expect, it, vi } from 'vitest';
import { getStockFundamentals } from './api.ts';
import { fundamentalCell, fundamentalsBasis, fundamentalsNote, lossUnknown } from './fundamentals.ts';
import type { FundamentalsSnapshot, StockFundamentals } from './model.ts';

const snapshot: FundamentalsSnapshot = {
  date: '2026-11-23', currency: 'KRW', price: 70000, shares: 1000, marketCap: 70_000_000, eps: -500, bps: 20000, dps: 1400,
  per: null, pbr: 3.5, dividendYield: 2, roe: -2.5, foreignRate: null, period: '2025', quoteSource: 'kis',
  statementSource: 'dart', dividendSource: 'dart', incomeEnd: null, missing: { per: 'deficit', foreignRate: 'no-data' },
};

function answer(latest: FundamentalsSnapshot | null, over: Partial<StockFundamentals> = {}): StockFundamentals {
  return { symbol: '005930', currency: 'KRW', configured: true, tracked: true, latest, ...over };
}

afterEach(() => vi.unstubAllGlobals());

describe('fundamentals', () => {
  it('shows figures, and a dash with the reason of a missing one', () => {
    const data = answer(snapshot);
    expect(fundamentalCell(data, 'pbr')).toEqual({ text: '3.5배', reason: null });
    expect(fundamentalCell(data, 'dividendYield')).toEqual({ text: '2.00%', reason: null });
    expect(fundamentalCell(data, 'per')).toEqual({ text: '적자', reason: null });
    expect(fundamentalCell(data, 'foreignRate')).toEqual({ text: '—', reason: '자료 없음' });
    expect(fundamentalCell(null, 'per')).toEqual({ text: '…', reason: null });
  });

  it('says why there is no snapshot yet', () => {
    expect(fundamentalCell(answer(null, { configured: false }), 'per').reason).toBe('한국투자증권 미설정');
    expect(fundamentalCell(answer(null, { tracked: false }), 'per').reason).toBe('관심 종목만 수집');
    expect(fundamentalCell(answer(null), 'per').reason).toBe('수집 대기');
  });

  it('names the sources', () => {
    expect(fundamentalsNote(snapshot)).toBe('11/23 수집 · 시세 한국투자증권 · 재무 DART 2025 사업보고서');
    const us: FundamentalsSnapshot = { ...snapshot, currency: 'USD', period: null, statementSource: 'kis', dividendSource: 'kis' };
    expect(fundamentalsNote(us)).toBe('11/23 수집 · 시세 한국투자증권 · 재무 한국투자증권(종목마다 지난 사업연도 또는 최근 4분기) · 배당 최근 1년');
    expect(fundamentalsNote({ ...us, dividendSource: 'yahoo' })).toMatch(/ · 배당 야후 최근 1년$/);
    expect(fundamentalsNote({ ...snapshot, period: null })).toBe('11/23 수집 · 시세 한국투자증권');
  });

  it('says what each ratio is measured on', () => {
    expect(fundamentalsBasis(snapshot)).toEqual({ per: '2025년 실적', pbr: '2025년 말', dividendYield: '2025년 배당' });
    expect(fundamentalsBasis({ ...snapshot, currency: 'USD', period: null, statementSource: 'kis' }))
      .toEqual({ per: '최근 실적', pbr: '최근 결산', dividendYield: '최근 1년 배당' });
  });

  it('says when a US profit may be a loss the quote source writes without its minus', () => {
    const us: FundamentalsSnapshot = { ...snapshot, currency: 'USD', period: null, statementSource: 'kis', eps: 9.15, per: 16.8, missing: {} };
    expect(lossUnknown(us)).toBe(true);
    expect(fundamentalsBasis(us).per).toBe('적자 미확인');
    expect(fundamentalsNote(us)).toMatch(/ · 한국투자증권은 적자도 부호 없이 주는데 SEC에 최근 4분기 순이익이 없어 적자인지 확인하지 못함$/);
    const known = { ...us, incomeEnd: '2026-09-30' };
    expect(lossUnknown(known)).toBe(false);
    expect(fundamentalsBasis(known).per).toBe('최근 실적');
    expect(fundamentalsNote(known)).toMatch(/ · 적자 여부 SEC 공시\(2026-09-30까지 4분기 순이익\)$/);
    // A loss, a missing EPS and a domestic stock have nothing to doubt.
    for (const over of [{ eps: -9.15 }, { eps: null }, { currency: 'KRW' as const }]) expect(lossUnknown({ ...us, ...over })).toBe(false);
  });

  it('reads the API answer and rejects a null figure without a known reason', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...answer(snapshot), extra: 1 })));
    expect(await getStockFundamentals('005930')).toEqual(answer(snapshot));
    const bad = { ...snapshot, missing: { per: 'deficit', foreignRate: 'secret' } };
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...answer(snapshot), latest: bad })));
    await expect(getStockFundamentals('005930')).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
  });
});
