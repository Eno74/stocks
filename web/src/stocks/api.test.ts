import { afterEach, describe, expect, it, vi } from 'vitest';
import { createManualTrade, getStockQuotes, STOCKS_NOT_ALLOWED, STOCKS_NOT_CONFIGURED, STOCKS_OVERSOLD } from './api.ts';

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

  it('maps an oversold manual trade to the 409 message', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('private', { status: 409 })));
    await expect(createManualTrade({
      accountId: 1, date: '2026-11-04', symbol: '005930', side: 'sell', quantity: 16, price: 300, fee: 0,
    })).rejects.toThrow(STOCKS_OVERSOLD);
  });
});
