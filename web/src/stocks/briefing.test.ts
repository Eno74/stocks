import { describe, expect, it } from 'vitest';
import { briefingLines, nearTheses } from './briefing.ts';
import type { MarketIndex, PriceAlert, StockEvent, StockQuote, StockThesis } from './model.ts';

function thesis(id: number, symbol: string, direction: 'up' | 'down', start: number, target: number, close: number | null, status: StockThesis['status'] = 'open'): StockThesis {
  return {
    id, symbol, name: symbol, currency: 'USD', direction, startPrice: start, startDate: '2026-10-01', startAt: '2026-10-01T00:00:00Z',
    targetPrice: target, deadline: '2027-03-31', note: '', createdAt: '', updatedAt: '', status, resolvedDate: null, resolvedPrice: null,
    canceledAt: null, latest: close === null ? null : { date: '2026-12-04', close },
  };
}

describe('theses near target', () => {
  it('lists open theses within 5% of the target at the price now, nearest first', () => {
    const list = [
      thesis(1, 'AAA', 'up', 80, 100, 90), // 10% left at the close, 4% at the quote
      thesis(2, 'BBB', 'up', 80, 100, 98),
      thesis(3, 'CCC', 'down', 120, 100, 103),
      thesis(4, 'DDD', 'up', 80, 100, 99, 'achieved'),
      thesis(5, 'EEE', 'up', 80, 100, null),
      thesis(6, 'FFF', 'up', 80, 100, 101),
    ];
    const near = nearTheses(list, new Map([['AAA', 96]]));
    expect(near.map((n) => n.thesis.id)).toEqual([6, 2, 3, 1]);
    // Past the target counts as no move left; progress runs from the start price to the target.
    expect(near[0]).toMatchObject({ left: 0, progress: 1 });
    expect(near[1]?.left).toBeCloseTo(2 / 98);
    expect(near[1]?.progress).toBeCloseTo(0.9);
    expect(near[2]?.progress).toBeCloseTo(17 / 20);
    expect(near[3]?.price).toBe(96);
  });
});

describe('morning lines', () => {
  const quote = (symbol: string, changeRate: number | null): StockQuote => ({
    symbol, name: symbol, market: 'NASDAQ', currency: 'USD', price: 1, previousClose: 1, change: null, changeRate, at: null,
  });
  const nasdaq: MarketIndex = { code: 'COMP', name: '나스닥', value: 1, change: 1, changeRate: 0.65, at: null, error: null, history: [] };
  const earnings: StockEvent = {
    symbol: '0DEMO2', name: '누리반도체', kind: 'earnings', date: '2026-12-03', estimated: false, timing: 'post', amount: null,
    exDate: null, shares: null, source: 'dart',
  };
  const alert = (armed: boolean) => ({ armed }) as PriceAlert;

  it('says how the US session went, what is on today and what is close', () => {
    const lines = briefingLines({
      today: '2026-12-03',
      indices: [nasdaq],
      quotes: [quote('ACM1', 1.2), quote('FLX1', -0.4), quote('0DEMO2', 2), quote('CYN1', null)],
      events: [earnings, { ...earnings, date: '2026-12-04' }],
      near: 2,
      alerts: [alert(true), alert(false), alert(true)],
    });
    expect(lines).toEqual([
      '밤사이 미국: 나스닥 +0.65%, 관심 2종목 중 1종목 상승',
      '오늘 일정: 누리반도체 실적 발표(장 마감 후)',
      '가설 근접 2건 · 알림 대기 2건',
    ]);
  });

  it('leaves out what is not known yet', () => {
    expect(briefingLines({ today: '2026-12-03', indices: null, quotes: null, events: null, near: null, alerts: null }))
      .toEqual(['오늘 일정: 없음']);
  });
});
