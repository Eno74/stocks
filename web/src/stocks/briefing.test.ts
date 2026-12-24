import { describe, expect, it } from 'vitest';
import { briefingHeadline, briefingLines, type NearThesis, nearTheses, pickRecent, recentFilingText } from './briefing.ts';
import type { MarketIndex, MarketWeather, PriceAlert, RecentFiling, StockEvent, StockQuote, StockReturns, StockThesis } from './model.ts';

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
    // Past the target counts as no move left.
    expect(near[0]?.left).toBe(0);
    expect(near[1]?.left).toBeCloseTo(2 / 98);
    expect(near[2]?.left).toBeCloseTo(3 / 103);
    expect(near[3]?.price).toBe(96);
  });
});

const quote = (symbol: string, changeRate: number | null): StockQuote => ({
  symbol, name: symbol, market: 'NASDAQ', currency: 'USD', price: 1, previousClose: 1, change: null, changeRate, at: null,
});
const nearOf = (name: string, left: number): NearThesis => ({ thesis: { ...thesis(1, 'AAA', 'up', 80, 100, 99), name }, price: 99, left });
const weatherWith = (risks: number): MarketWeather => ({
  status: 'ok', weather: risks === 0 ? 'clear' : 'partly-cloudy', risks, updatedAt: null, signals: [],
});

describe('morning headline', () => {
  it('leads with the biggest watchlist move and ends with the nearest thesis', () => {
    const quotes = [quote('ACM1', 1.2), quote('FLX1', -5.08), quote('CYN1', null)];
    expect(briefingHeadline({ quotes, near: [nearOf('Cyan Cloud', 0.021)], weather: weatherWith(1) }))
      .toBe('FLX1 5.08% 내려 관심 종목 가운데 가장 크게 움직였고, Cyan Cloud 가설은 목표가까지 2.1% 남았습니다.');
    expect(briefingHeadline({ quotes, near: [nearOf('새벽바이오', 0)], weather: null }))
      .toBe('FLX1 5.08% 내려 관심 종목 가운데 가장 크게 움직였고, 새벽바이오 가설이 목표가에 닿았습니다.');
  });

  it('falls back to the weather risks, then to the move alone', () => {
    const quotes = [quote('ACM1', 1.2)];
    expect(briefingHeadline({ quotes, near: [], weather: weatherWith(2) }))
      .toBe('ACM1 1.20% 올라 관심 종목 가운데 가장 크게 움직였고, 시장 날씨의 위험 신호가 2개 켜졌습니다.');
    expect(briefingHeadline({ quotes, near: null, weather: weatherWith(0) })).toBe('ACM1 1.20% 올라 관심 종목 가운데 가장 크게 움직였습니다.');
    expect(briefingHeadline({ quotes: [quote('ACM1', 0.001)], near: null, weather: null })).toBe('관심 종목 시세가 전일과 같습니다.');
  });

  it('is null while nothing is known', () => {
    expect(briefingHeadline({ quotes: null, near: null, weather: null })).toBeNull();
    expect(briefingHeadline({ quotes: [], near: [nearOf('A', 0.03)], weather: null })).toBe('A 가설은 목표가까지 3.0% 남았습니다.');
  });
});

describe('morning lines', () => {
  const nasdaq: MarketIndex = { code: 'COMP', name: '나스닥', value: 101, change: 1, changeRate: 0.65, at: null, error: null,
    history: [{ date: '2026-12-01', close: 100 }, { date: '2026-12-02', close: 101 }] };
  const closed = (symbol: string, date: string, change: number | null) => ({
    symbol, date, close: 1, returns: { '1d': change === null ? null : { from: '2026-12-01', change } },
  }) as StockReturns;
  const earnings: StockEvent = {
    symbol: '0DEMO2', name: '누리반도체', kind: 'earnings', date: '2026-12-03', estimated: false, timing: 'post', amount: null,
    exDate: null, shares: null, source: 'dart',
  };
  const now = new Date('2026-12-03T00:00:00Z');
  const alert = (armed: boolean, firedAt: string | null = null): PriceAlert => ({
    id: 1, symbol: 'ACM1', name: 'Acme', currency: 'USD', direction: 'above', price: 100, createdAt: '', armed, firedAt, firedPrice: null,
  });
  const filing: RecentFiling = {
    symbol: '0DEMO1', name: '가람전자', date: '2026-12-02', report: null, changes: 0,
    filing: { id: 'a', date: '2026-12-02', at: null, kind: 'periodic', title: '분기보고서', form: '', url: null, estimated: false, timing: null, source: 'dart', important: false },
  };
  const report: RecentFiling = {
    symbol: '0DEMO1', name: '가람전자', date: '2026-12-01', filing: null, changes: 1,
    report: { date: '2026-12-01', broker: '두레투자', direction: 'up', field: 'target', from: 160300, to: 171900 },
  };

  it('labels the US session, today, new filings and the alerts', () => {
    const lines = briefingLines({
      now,
      today: '2026-12-03',
      indices: [nasdaq],
      quotes: null,
      returns: [closed('ACM1', '2026-12-02', 0.012), closed('FLX1', '2026-12-02', -0.004), closed('0DEMO2', '2026-12-02', 0.02),
        closed('CYN1', '2026-12-02', null)],
      events: [earnings, { ...earnings, date: '2026-12-04' }],
      near: [nearOf('A', 0.01), nearOf('B', 0.02)],
      alerts: [alert(true), alert(false, '2026-12-02T05:00:00Z'), alert(true, '2026-11-20T05:00:00Z')],
      weather: null,
      recent: { dart: true, consensus: true, items: [filing, report] },
    });
    expect(lines).toEqual([
      { label: '미국 장', text: '12/2 정규장 나스닥 +0.65%. 미국 관심 종목 2개 중 1개가 올랐습니다.' },
      { label: '오늘 일정', text: '누리반도체 실적 발표(장 마감 후).' },
      { label: '새 자료', text: '지난 7일 동안 공시 1건, 리포트 1건이 들어왔고, 가장 최근은 가람전자 분기보고서입니다.' },
      { label: '알림', text: 'Acme $100.00 이상 알림이 울렸습니다. 대기 2건, 가설 근접 2건.' },
    ]);
  });

  it('counts the US stocks in the session of the indices, not at the prices after it', () => {
    const line = (at: string, over: { nasdaq?: Partial<MarketIndex>; returns?: StockReturns[] } = {}) => briefingLines({
      now: new Date(at), today: '2026-12-03', indices: [{ ...nasdaq, ...over.nasdaq }], quotes: [quote('ACM1', -1), quote('FLX1', -2)],
      returns: over.returns ?? [closed('ACM1', '2026-12-02', 0.01), closed('FLX1', '2026-12-02', 0.02)],
      events: null, near: null, alerts: null, weather: null, recent: null,
    })[0]?.text;
    expect(line('2026-12-03T03:00:00Z')).toBe('12/2 정규장 나스닥 +0.65%. 미국 관심 종목 2개 중 2개가 올랐습니다.'); // noon in Seoul
    expect(line('2026-12-03T15:00:00Z')).toBe('나스닥 +0.65%. 미국 관심 종목 2개 중 0개가 올랐습니다.'); // 10:00 in New York
    // A symbol without a close of that session is not counted; nor is any once the index is past its stored close.
    expect(line('2026-12-03T03:00:00Z', { returns: [closed('ACM1', '2026-12-02', 0.01), closed('FLX1', '2026-12-01', 0.02)] }))
      .toBe('12/2 정규장 나스닥 +0.65%. 미국 관심 종목 1개 중 1개가 올랐습니다.');
    expect(line('2026-12-03T21:10:00Z', { nasdaq: { value: 105 } })).toBe('나스닥 +0.65%.');
  });

  it('keeps every symbol in a short list of a busy week', () => {
    const busy = ['A', 'A', 'A', 'B', 'A', 'C', 'A'].map((symbol, i): RecentFiling => ({ ...filing, symbol, date: `2026-12-0${9 - i}` }));
    expect(pickRecent(busy, 3).map((f) => f.symbol + f.date.slice(-1))).toEqual(['A9', 'B6', 'C4']);
    expect(pickRecent(busy, 5).map((f) => f.symbol + f.date.slice(-1))).toEqual(['A9', 'A8', 'A7', 'B6', 'C4']);
    expect(pickRecent(busy, 2).map((f) => f.symbol)).toEqual(['A', 'B']);
    expect(pickRecent(busy, 20)).toEqual(busy);
  });

  it('leaves out what is not known yet', () => {
    expect(briefingLines({ now, today: '2026-12-03', indices: null, quotes: null, returns: null, events: null, near: null, alerts: null, weather: null, recent: null }))
      .toEqual([{ label: '오늘 일정', text: '잡힌 일정이 없습니다.' }]);
    expect(briefingLines({
      now, today: '2026-12-03', indices: null, quotes: null, returns: null, events: null, near: null, alerts: null, weather: null,
      recent: { dart: true, consensus: false, items: [] },
    })[1]).toEqual({ label: '새 자료', text: '지난 7일 동안 들어온 공시·리포트가 없습니다.' });
  });

  it('names a report by its symbol, field and prices', () => {
    expect(recentFilingText(report)).toBe('가람전자 목표주가 160,300원에서 171,900원');
    const opinion: RecentFiling = {
      symbol: 'ACM1', name: 'Acme', date: '2026-12-01', filing: null, changes: 1,
      report: { date: '2026-12-01', broker: '두레투자', direction: 'down', field: 'opinion', from: 'buy', to: 'hold' },
    };
    expect(recentFilingText(opinion)).toBe('Acme 투자의견 매수에서 중립');
  });
});
