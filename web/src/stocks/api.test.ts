import { afterEach, describe, expect, it, vi } from 'vitest';
import { getStockGrades, getStockQuotes, isStockGradeList, STOCKS_NOT_ALLOWED, STOCKS_NOT_CONFIGURED } from './api.ts';

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('stocks API', () => {
  const quote = {
    symbol: '005930', name: '삼성전자', market: 'KOSPI', currency: 'KRW', price: 71200,
    previousClose: 70000, change: 1200, changeRate: 1.7143, at: '2026-11-18T10:00:00+09:00',
  };

  it('requests quotes with the joined symbols and keeps known fields', async () => {
    const fetchMock = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) =>
      Response.json([{ ...quote, extra: 1 }]));
    vi.stubGlobal('fetch', fetchMock);
    expect(await getStockQuotes(['005930', 'AAPL'])).toEqual([quote]);
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/api/stocks/quotes?symbols=005930%2CAAPL');
  });

  it('rejects a price sent as a string', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => Response.json([{ ...quote, price: '71200' }])));
    await expect(getStockQuotes(['005930'])).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
  });

  it.each([[403, STOCKS_NOT_ALLOWED], [503, STOCKS_NOT_CONFIGURED]])('maps %i to a fixed message', async (status, message) => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('private', { status })));
    await expect(getStockQuotes(['005930'])).rejects.toThrow(message);
  });

  it('reads five-step grades, and a list cached before the graded flag as all graded', async () => {
    const factors = ['momentum', 'revision', 'value', 'quality', 'flow'].map((id) => (
      { id, graded: id === 'momentum', status: 'no-data', percentile: null, basis: null, metrics: {}, remaining: null, waitFor: null }));
    const grade = {
      symbol: 'AAPL', date: '2026-11-24', grade: 2, score: 0.9, basis: 'universe', rank: 11, count: 103,
      nextUp: null, fallBelow: 0.75, monthAgo: null, direction: null, factors, preview: false,
    };
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ grades: [grade] })));
    expect((await getStockGrades()).grades[0]?.factors.map((f) => f.graded)).toEqual([true, false, false, false, false]);

    const cached = { grades: [{ ...grade, factors: factors.map(({ graded: _, ...f }) => f) }] };
    vi.stubGlobal('fetch', vi.fn(async () => Response.json(cached)));
    expect((await getStockGrades()).grades[0]?.factors.every((f) => f.graded)).toBe(true);
    // A grade of the seven-step scale is not shown as if it were one of five.
    expect(isStockGradeList({ grades: [{ ...grade, grade: 3 }] })).toBe(false);
  });
});
