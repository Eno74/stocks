import { describe, expect, it } from 'vitest';
import type { TradingOutlook, TradingPendingOrder, TradingSleeveOutlook, TradingStatus } from '../lib/model.ts';
import { nextLines, restLabel, sleeveLine, sleeveRows, waitLabel } from './tradingOutlook.ts';

// Made-up values throughout.
const names = new Map([['0DTF01', '가람 미국대형주']]);
const order = (o: Partial<TradingPendingOrder>): TradingPendingOrder => ({
  symbol: '0DTF01', market: 'KR', side: 'buy', shares: 10, skip: 'window', outcome: '', at: '2026-12-22T00:05:00Z', ...o,
});
const sleeve = (s: Partial<TradingSleeveOutlook>): TradingSleeveOutlook => ({
  id: 'dca', strategy: 'accumulate', rest: '', partial: false, waits: false, leftover: 0, due: null, orders: [], ...s,
});
const outlook = (sleeves: TradingSleeveOutlook[], halt: TradingOutlook['halt'] = 'active'): TradingOutlook => ({
  at: '2026-12-21T11:00:00Z', halt, sleeves,
});
const status = (a: TradingOutlook | null, b: TradingOutlook | null = null, halt: TradingStatus['halt'] = 'active') => ({
  halt, changedBy: 'auto', reason: 'daily_stale', outlook: a, trialOutlook: b,
}) as unknown as TradingStatus;

describe('restLabel', () => {
  it('names each part the engine logs and keeps an unknown one as written', () => {
    expect(restLabel("the best candidate's return is not above cash: every slot holds the cash symbol"))
      .toBe('현금 대기: 1위 후보의 12개월 수익이 현금보다 낮음');
    expect(restLabel('the best candidate is not above its moving average: every slot holds the cash symbol'))
      .toBe('현금 대기: 1위 후보가 이동평균 아래');
    expect(restLabel("1 of 3 candidates lack a fresh earnings report; 2 of 3 candidates' latest reports have no estimate stored before the release"))
      .toBe('후보 3개 중 1개 최근 실적 발표 없음 · 후보 3개 중 2개 발표 전 예상치 없음');
    expect(restLabel('2 of 5 picks wait on a veto (earnings 1, offering 1); 1 holdings without a grade or filings are held'))
      .toBe('고른 5종목 중 2종목 거부권 대기(실적 발표 전후 1, 유상증자 공시 1) · 등급·공시 없는 보유 1종목은 그대로 둠');
    expect(restLabel('a new reason')).toBe('a new reason');
  });
});

describe('sleeveLine', () => {
  it('says what a sleeve waits on, why it rests, its leftover and its next change', () => {
    expect(sleeveLine(sleeve({ orders: [order({})], due: '2026-12-31T15:00:00Z' }), names))
      .toBe('가람 미국대형주(0DTF01) 매수 10주 · 장 열리면 12. 22. 09:05 · 다음 적립 1. 1.');
    expect(sleeveLine(sleeve({ id: 'drift', strategy: 'earnings_drift', leftover: 41_200, rest: 'no candidates' }), names))
      .toBe('후보 없음 · 1주 값에 못 미치는 41,200원은 현금 묶음으로');
    // A book without a cash sleeve keeps it as won.
    expect(sleeveRows(status(outlook([sleeve({ leftover: 41_200 })])), names)[0]?.line).toBe('1주 값에 못 미치는 41,200원은 현금으로 둠');
    expect(sleeveLine(sleeve({ id: 'cash', strategy: 'park' }), names)).toBe('목표대로 보유');
    expect(sleeveLine(sleeve({ id: 'cash', strategy: 'park', waits: true }), names)).toBe('다른 묶음의 판단을 기다림(시세 없는 묶음이 있음)');
  });

  it('names each hold of a pending order', () => {
    expect(waitLabel(order({ skip: 'stopped', at: null }))).toBe('시장 조치로 막힘');
    expect(waitLabel(order({ skip: 'rejected', side: '', at: '2026-12-21T01:30:00Z' }))).toBe('위험 검사 거절 · 12. 21. 10:30 다시');
    expect(waitLabel(order({ skip: '', outcome: 'wait', at: null }))).toBe('쿨다운·시세·호가 대기');
  });
});

describe('nextLines', () => {
  const a = outlook([sleeve({ orders: [order({ at: '2026-12-22T00:05:00Z' })] }),
    sleeve({ id: 'momentum', strategy: 'dual_momentum', orders: [order({ symbol: '0DTF02', shares: 3, at: '2026-12-21T11:01:00Z', skip: 'busy' })] })]);

  it('takes the order that may go first and adds book B only where it differs', () => {
    expect(nextLines(status(null), names)).toBeNull();
    expect(nextLines(status(a, a), names)).toEqual({ a: '0DTF02 매수 3주 · 앞 주문 처리 뒤 · 듀얼 모멘텀', b: null });
    const b = outlook([sleeve({ due: '2026-12-31T15:00:00Z' })]);
    expect(nextLines(status(a, b), names)?.b).toBe('예정된 주문 없음 · 정기 적립 다음 적립 1. 1.');
  });

  it('orders nothing while halted', () => {
    expect(nextLines(status(a, null, 'halted'), names)?.a).toBe('없음 · 정지 중에는 주문하지 않습니다(일봉 수집 밀림)');
  });

  it('lists book B beside a sleeve only when its line differs', () => {
    const b = outlook([sleeve({ orders: [order({ shares: 8 })] }), a.sleeves[1] as TradingSleeveOutlook]);
    const rows = sleeveRows(status(a, b), names);
    expect(rows.map((r) => [r.label, r.trial])).toEqual([
      ['정기 적립', '가람 미국대형주(0DTF01) 매수 8주 · 장 열리면 12. 22. 09:05'], ['듀얼 모멘텀', null],
    ]);
    // Only what book B adds; its whole line when it only leaves something out.
    const due = '2026-12-31T15:00:00Z';
    const withDue = outlook([sleeve({ due, orders: [order({})] })]);
    expect(sleeveRows(status(withDue, outlook([sleeve({ due, orders: [order({ shares: 8 })] })])), names)[0]?.trial)
      .toBe('가람 미국대형주(0DTF01) 매수 8주 · 장 열리면 12. 22. 09:05');
    expect(sleeveRows(status(withDue, outlook([sleeve({ due })])), names)[0]?.trial).toBe('대기 주문 없음 · 다음 적립 1. 1.');
    expect(sleeveRows(status(withDue, outlook([])), names)[0]?.trial).toBe('묶음 없음');
  });
});
