import { describe, expect, it } from 'vitest';
import type { TradingFill, TradingIntent, TradingSignal } from '../lib/model.ts';
import { fillReason, fillText, tradeMarks } from './tradeMarks.ts';

function signal(over: Partial<TradingSignal> = {}): TradingSignal {
  return {
    id: 1, sleeve: 'dca', strategy: 'accumulate', version: 1, mode: 'paper', asOf: '2026-12-01T01:00:00Z', symbol: 'X',
    targetKind: 'quantity', target: 10, evidence: {}, createdAt: '2026-12-01T01:00:00Z', note: null, ...over,
  };
}

let ids = 0;

function fill(over: { book?: 'A' | 'B'; date?: string; at?: string; quantity?: number; price?: number; review?: TradingFill['review'] } = {},
  intent: Partial<TradingIntent> = {}): TradingFill {
  ids++;
  const quantity = over.quantity ?? 10;
  return {
    book: over.book ?? 'A', date: over.date ?? '2026-12-01', at: over.at ?? `2026-12-01T01:${String(ids % 60).padStart(2, '0')}:00Z`,
    quantity, price: over.price ?? 21_100, review: over.review ?? null,
    intent: {
      id: ids, clientOrderId: `c-${ids}`, sleeve: 'dca', signalId: 1, broker: 'paper', mode: 'paper', symbol: 'X', market: 'KR',
      currency: 'KRW', side: 'buy', orderType: 'limit', quantity, limitPrice: 21_100, expectedAmount: quantity * 21_100,
      filledQuantity: quantity, riskPassed: true, risk: null, state: 'filled', brokerOrderId: '1', createdAt: '2026-12-01T01:00:00Z',
      updatedAt: '2026-12-01T01:00:00Z', signal: signal(), ...intent,
    },
  };
}

describe('the fill marks', () => {
  const dates = ['2026-12-01', '2026-12-02', '2026-12-03', '2026-12-04'];

  it('make one mark per bar, side and book, buys before sells and book A before B', () => {
    const late = fill({ date: '2026-12-02', at: '2026-12-02T05:00:00Z' });
    const early = fill({ date: '2026-12-02', at: '2026-12-02T01:00:00Z' });
    const b = fill({ book: 'B', date: '2026-12-02' });
    const sell = fill({ date: '2026-12-02' }, { side: 'sell' });
    const marks = tradeMarks(dates, [b, sell, late, early]);
    expect([...marks.keys()]).toEqual([1]);
    const list = marks.get(1) ?? [];
    expect(list.map((m) => `${m.side}${m.book}${m.fills.length}`)).toEqual(['buyA2', 'buyB1', 'sellA1']);
    expect(list[0]?.fills).toEqual([early, late]);
  });

  it('put a fill on a day without a bar on the bar before it and leave out one before the first bar', () => {
    const marks = tradeMarks(dates, [fill({ date: '2026-12-06' }), fill({ date: '2026-11-30' })]);
    expect([...marks.keys()]).toEqual([3]);
    expect(tradeMarks(['2026-11-30', '2026-12-07'], [fill({ date: '2026-12-04' })]).has(0)).toBe(true);
  });

  it('are none without fills or bars', () => {
    expect(tradeMarks(dates, []).size).toBe(0);
    expect(tradeMarks([], [fill()]).size).toBe(0);
  });
});

describe('why a fill happened', () => {
  it('names the installment of the accumulation', () => {
    const r = fillReason(fill({}, { signal: signal({ evidence: { installment: 3, months: 12, goal_krw: 687_500 } }) }));
    expect(r).toEqual({ sleeve: '정기 적립', rule: '정기 적립 3/12회차분 매수', facts: ['목표 원가 687,500원까지'], blocked: [] });
    expect(fillText(fill({ quantity: 12, price: 21_100 }))).toBe('매수 12주 · 21,100원');
  });

  it('ranks the momentum pick and tells a sold candidate below cash from one outranked', () => {
    const evidence = { return_AAA: 0.124, return_BBB: 0.021, cash_return: 0.031, picks: 1 };
    const pick = fillReason(fill({}, { symbol: 'AAA', signal: signal({ strategy: 'dual_momentum', evidence }) }));
    expect(pick.sleeve).toBe('듀얼 모멘텀');
    expect(pick.rule).toBe('12개월 수익률 1위로 고른 종목');
    expect(pick.facts).toEqual(['12개월 AAA +12.4% · BBB +2.1% · 현금 +3.1%']);
    const below = fillReason(fill({}, { symbol: 'BBB', side: 'sell', signal: signal({ strategy: 'dual_momentum', evidence }) }));
    expect(below.rule).toBe('12개월 수익률이 현금 ETF 이하라 정리');
    const outranked = fillReason(fill({}, { symbol: 'BBB', side: 'sell',
      signal: signal({ strategy: 'dual_momentum', evidence: { ...evidence, cash_return: 0.01 } }) }));
    expect(outranked.rule).toBe('순위 2위로 밀려 고른 종목에서 빠짐');
    expect(fillReason(fill({}, { symbol: 'CASH', signal: signal({ strategy: 'dual_momentum', evidence }) })).rule)
      .toBe('고른 종목이 없는 칸을 현금 ETF로 채움(고른 종목 1개)');
  });

  it('says what held a stocks pick back: the veto of other picks, the reviewer', () => {
    const r = fillReason(fill({ review: { symbol: 'X', verdict: 'pass', reason: '특이 사항 없음', at: '2026-12-01T00:00:00Z' } }, {
      signal: signal({ strategy: 'stocks', evidence: { month_end: 20261130, rank: 1, grade: 2, score: 0.91, picks: 2, budget_krw: 100_000,
        price_krw: 56_785 }, note: { rest: '1 of 2 picks wait on a veto (earnings 1, filings unread 1); 1 holdings without a grade or filings are held',
        held: 0, want: 1, shares: 1, order: 1 } }),
    }));
    expect(r.sleeve).toBe('종목 판단');
    expect(r.rule).toBe('등급 순위 1위, 고른 2종목 중 하나');
    expect(r.facts).toEqual([
      '월말 2026-11-30 등급 순위(등급 +2, 점수 0.91)', '종목 몫 100,000원까지', '보유 0주 → 목표 1주',
      '평가자 통과: 특이 사항 없음',
    ]);
    expect(r.blocked).toEqual(['고른 2종목 중 1종목은 거부권으로 진입 보류(실적 발표 전후 1, 공시를 읽지 못함 1)', '등급·공시가 없는 보유 1종목은 그대로 둠']);
  });

  it('counts the cuts of the order: the EWMA multiplier, the order amount, the risk check, a partial fill', () => {
    const r = fillReason(fill({ quantity: 4 }, {
      quantity: 6, state: 'canceled',
      signal: signal({ strategy: 'dual_momentum', evidence: {}, note: { held: 0, want: 20, shares: 13, order: 8, multiplier: 0.68, source: 'ewma' } }),
    }));
    expect(r.blocked).toEqual([
      'EWMA 변동성 축소 ×0.68: 목표 20주 → 13주', '주문 1건 한도로 13주 중 8주만 주문(나머지는 다음 주문)', '위험 검사가 8주를 6주로 줄임',
      '6주 중 4주만 체결(나머지 취소)',
    ]);
  });

  it('tells an order that took the place of unfilled ones', () => {
    const r = fillReason(fill({}, { signal: signal({ note: { held: 0, want: 10, shares: 10, order: 10, reprice: 2, first: 21_000 } }) }));
    expect(r.blocked).toEqual(['앞 주문 2건이 체결되지 않아 지정가를 다시 매겨 냄(처음 21,000원)']);
  });

  it('holds up without a signal, a note or values', () => {
    expect(fillReason(fill({}, { signal: undefined, sleeve: 'cash' }))).toEqual({ sleeve: 'cash', rule: '판단 기록 없음', facts: [], blocked: [] });
    expect(fillReason(fill({}, { side: 'sell', signal: signal({ strategy: 'stocks', evidence: null }) })).rule).toBe('설정 후보에서 빠진 종목 정리');
    expect(fillReason(fill({}, { signal: signal({ strategy: 'earnings_drift', evidence: { session: 0, surprise: 0.1098, eps: 0.91,
      estimate: 0.82 } }) })).rule).toBe('실적 서프라이즈 +11.0%, 발표 뒤 1번째 거래일에 진입');
    expect(fillReason(fill({}, { signal: signal({ strategy: 'stocks', evidence: {}, note: { rest: 'something new', held: 0, want: 0, shares: 0,
      order: 0 } }) })).blocked).toEqual(['something new']);
  });
});
