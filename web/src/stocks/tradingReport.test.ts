import { describe, expect, it } from 'vitest';
import type { TradingCurvePoint, TradingIntent, TradingRiskVerdict, TradingStatus } from '../lib/model.ts';
import {
  auditText,
  comparisonVerdict,
  curveStats,
  evidenceText,
  filterIntents,
  intentOutcome,
  logSpan,
  premiumText,
  sleeveWeights,
  heldSymbols,
  dayCounts,
  timeline,
  totalReturn,
  yardstick,
} from './tradingReport.ts';

// Made-up values throughout.
const point = (date: string, equity: number, kind: TradingCurvePoint['kind'] = 'close'): TradingCurvePoint => ({ date, kind, equity });

describe('curveStats', () => {
  it('has no return before a day ends and measures the drawdown from the running peak', () => {
    expect(curveStats([point('2026-12-21', 1_000, 'start')], 1_000)).toEqual({ returnRate: null, maxDrawdown: 0 });
    const s = curveStats([point('2026-12-21', 1_000, 'start'), point('2026-12-21', 1_100), point('2026-12-22', 990),
      point('2026-12-23', 1_050, 'now')], 1_000);
    expect(s.returnRate).toBeCloseTo(0.05);
    expect(s.maxDrawdown).toBeCloseTo(0.1);
  });

  it('counts a fall below the capital from the first day', () => {
    expect(curveStats([point('2026-12-21', 1_000, 'start'), point('2026-12-21', 970, 'now')], 1_000).maxDrawdown).toBeCloseTo(0.03);
  });
});

describe('yardstick', () => {
  it('lets each point of drawdown saved cost half a point of return', () => {
    const y = yardstick({ returnRate: 0.04, maxDrawdown: 0.05 }, { returnRate: 0.05, maxDrawdown: 0.08 });
    expect(y.drawdownGain).toBeCloseTo(3);
    expect(y.allowed).toBeCloseTo(1.5);
    expect(y.returnGap).toBeCloseTo(-1);
    expect(y.meets).toBe(true);
    expect(yardstick({ returnRate: 0.02, maxDrawdown: 0.05 }, { returnRate: 0.05, maxDrawdown: 0.08 }).meets).toBe(false);
  });

  it('fails a deeper drawdown even with more return, and waits for a day to compare', () => {
    expect(yardstick({ returnRate: 0.1, maxDrawdown: 0.09 }, { returnRate: 0.05, maxDrawdown: 0.08 }).meets).toBe(false);
    expect(yardstick({ returnRate: null, maxDrawdown: 0 }, { returnRate: null, maxDrawdown: 0 }).meets).toBeNull();
  });
});

describe('comparisonVerdict', () => {
  const verdict = { drawdownGain: 0.021, returnCost: 0.009, allowed: 0.0105, pass: true };

  it('writes what book B gave and took in points and warns of a short sample', () => {
    const short = comparisonVerdict({ days: 10, minDays: 126, enough: false, verdict });
    expect(short.line).toBe('낙폭 +2.10%p 개선 · 연수익 −0.90%p · 양보 한도 1.05%p → 통과');
    expect(short.warning).toBe('표본 부족: 거래일 10일 / 최소 126일. 지금 수치는 참고만 하고 판정으로 쓰지 않습니다.');
    expect(comparisonVerdict({ days: 130, minDays: 126, enough: true, verdict }).warning).toBeNull();
  });

  it('fails a book that fell deeper and allows it nothing', () => {
    const worse = comparisonVerdict({ days: 130, minDays: 126, enough: true,
      verdict: { drawdownGain: -0.01, returnCost: -0.02, allowed: -0.005, pass: false } });
    expect(worse.pass).toBe(false);
    expect(worse.line).toContain('악화');
    expect(worse.line).toContain('양보 한도 0.00%p → 미통과');
  });
});

const book = { capital: 1_000_000, cash: 0, invested: 0, value: 0, realized: 0, dividends: 0, unrealized: 0, dayPnl: 0, drawdown: 0,
  ordersToday: 0 };

it('weighs each sleeve’s holdings against the account’s equity', () => {
  const status = {
    account: { ...book, realized: 10_000, unrealized: -10_000 },
    sleeves: [
      { ...book, id: 'dca', strategy: 'accumulate', weight: 0.55, value: 250_000, holdings: [] },
      { ...book, id: 'old', strategy: '', weight: null, value: null, holdings: [] },
    ],
  } as unknown as TradingStatus;
  expect(sleeveWeights(status)).toEqual([
    { id: 'dca', strategy: 'accumulate', target: 0.55, actual: 0.25 },
    { id: 'old', strategy: '', target: null, actual: null },
  ]);
});

describe('the home’s account lines', () => {
  const holding = (symbol: string, cost: number, value: number | null) => ({
    symbol, currency: 'KRW', quantity: 1, avgPrice: cost, cost, price: value, value, unrealized: value === null ? null : value - cost,
    fund: '', premium: null,
  });

  it('sums a symbol over the sleeves that hold it, largest first, unknown while one sleeve has no quote', () => {
    const status = {
      account: book,
      sleeves: [
        { ...book, id: 'dca', holdings: [holding('0DTF01', 100, 110), holding('0DTF03', 50, null)] },
        { ...book, id: 'momentum', holdings: [holding('0DTF01', 200, 190), holding('0DTF03', 70, 80), holding('0DTF02', 400, 420)] },
      ],
    } as unknown as TradingStatus;
    expect(heldSymbols(status)).toEqual([
      { symbol: '0DTF02', quantity: 1, cost: 400, value: 420, unrealized: 20 },
      { symbol: '0DTF01', quantity: 2, cost: 300, value: 300, unrealized: 0 },
      { symbol: '0DTF03', quantity: 2, cost: 120, value: null, unrealized: null },
    ]);
  });

  it('counts the realized profit, distributions included, into the total return', () => {
    const at = (over: Record<string, number | null>) =>
      totalReturn({ account: { ...book, ...over } } as unknown as TradingStatus);
    expect(at({ realized: 30_000, dividends: 5_000, unrealized: -10_000 })).toEqual({ won: 20_000, rate: 0.02 });
    expect(at({ unrealized: null })).toBeNull();
    expect(at({ realized: 1_000, unrealized: 0, capital: null })).toEqual({ won: 1_000, rate: null });
  });
});

const verdict = (over: Partial<TradingRiskVerdict> = {}): TradingRiskVerdict => ({
  outcome: 'pass', quantity: 2,
  sleeve: { outcome: 'pass', quantity: 2, checks: [{ check: 'order_amount', value: 42_900, limit: 500_000, ok: true }] },
  account: { outcome: 'pass', quantity: 2, checks: [{ check: 'daily_orders', value: 1, limit: 10, ok: true }] },
  ...over,
});

function intent(over: Partial<TradingIntent> = {}): TradingIntent {
  return {
    id: 1, clientOrderId: 'c-1', sleeve: 'dca', signalId: 1, broker: 'paper', mode: 'paper', symbol: '0DTF01', market: 'KR',
    currency: 'KRW', side: 'buy', orderType: 'limit', quantity: 2, limitPrice: 21_450, expectedAmount: 42_900, filledQuantity: 0,
    riskPassed: true, risk: verdict(), state: 'filled', brokerOrderId: '1', createdAt: '2026-12-21T01:05:00Z',
    updatedAt: '2026-12-21T01:07:00Z', events: [], ...over,
  };
}

describe('the order log', () => {
  const rejectedByRisk = intent({ id: 2, riskPassed: false, state: 'rejected', symbol: '0DTF02',
    risk: verdict({ outcome: 'reject', account: { outcome: 'reject', quantity: 0,
      checks: [{ check: 'price_band', value: 0.031, limit: 0.02, ok: false }] } }) });
  const skipped = intent({ id: 3, riskPassed: false, state: 'rejected', sleeve: 'momentum',
    risk: verdict({ outcome: 'reject', book: { state: 'ok', bid: 18_310, ask: 18_350, spreadBp: 21.8, ticks: 8, depthRatio: 0.0333,
      outcome: 'reject', checks: [{ check: 'spread_bp', value: 21.8, limit: 20, ok: false }] } }) });
  const brokerRejected = intent({ id: 4, state: 'rejected', events: [
    { id: 1, at: '2026-12-21T01:05:01Z', kind: 'sent', filledQuantity: null, avgPrice: null, fx: null, brokerOrderId: null, errorCode: null },
    { id: 2, at: '2026-12-21T01:05:02Z', kind: 'rejected', filledQuantity: null, avgPrice: null, fx: null, brokerOrderId: null,
      errorCode: 'paper-insufficient-holding' },
  ] });

  it('tells a risk rejection, a skipped buy and a broker’s rejection apart', () => {
    expect([intent(), rejectedByRisk, skipped, brokerRejected, intent({ state: 'accepted' }), intent({ state: 'stuck' })]
      .map(intentOutcome)).toEqual(['filled', 'risk', 'book', 'broker', 'open', 'unknown']);
  });

  it('counts a day’s orders past the risk check and those with a share filled', () => {
    expect(dayCounts([intent({ filledQuantity: 2 }), rejectedByRisk, intent({ state: 'partially_filled', filledQuantity: 1 }),
      intent({ state: 'accepted' })])).toEqual({ orders: 3, fills: 2 });
  });

  it('filters by sleeve, symbol and outcome together', () => {
    const all = [intent(), rejectedByRisk, skipped, brokerRejected];
    expect(filterIntents(all, { sleeve: '', symbol: '', outcome: '' })).toHaveLength(4);
    expect(filterIntents(all, { sleeve: 'dca', symbol: '0DTF01', outcome: '' }).map((i) => i.id)).toEqual([1, 4]);
    expect(filterIntents(all, { sleeve: 'dca', symbol: '', outcome: 'risk' }).map((i) => i.id)).toEqual([2]);
    expect(filterIntents(all, { sleeve: 'cash', symbol: '', outcome: '' })).toEqual([]);
  });

  it('reads an intent from the decision to the fill', () => {
    const filled = intent({
      signal: { id: 1, sleeve: 'dca', strategy: 'accumulate', version: 1, mode: 'paper', asOf: '2026-12-21T01:04:58Z', symbol: '0DTF01',
        targetKind: 'quantity', target: 18, evidence: { installment: 1, goal_krw: 229_166 }, createdAt: '2026-12-21T01:05:00Z' },
      risk: verdict({ book: { state: 'ok', bid: 21_445, ask: 21_450, spreadBp: 2.3, ticks: 1, depthRatio: 0.0022, outcome: 'pass',
        held: { since: '2026-12-21T01:01:00Z', checks: 4, bid: 21_420, ask: 21_455, spreadBp: 16.3, lastPrice: 21_450 } } }),
      events: [{ id: 3, at: '2026-12-21T01:07:00Z', kind: 'filled', filledQuantity: 2, avgPrice: 21_450, fx: 1, brokerOrderId: '1',
        errorCode: null }],
    });
    const steps = timeline(filled);
    expect(steps.map((s) => [s.kind, s.title, s.tone])).toEqual([
      ['decide', '판단 · 정기 적립', 'plain'], ['risk', '위험 검사 통과', 'ok'], ['book', '호가 보류 뒤 보냄', 'wait'], ['order', '체결', 'ok'],
    ]);
    expect(steps[0]?.lines).toEqual(['목표 18주', '적립 회차 1', '목표 원가 229,166원']);
    expect(steps[2]?.lines[0]).toBe('12. 21. 10:01부터 4번 미룸 (그때 스프레드 16.3bp)');
    expect(steps[3]?.lines).toEqual(['누적 2주 · 평균 21,450원']);
  });

  it('records the ETF premium read before sending, flagging one beyond its limit', () => {
    const at = '2026-12-21T01:04:59Z';
    const sent = intent({ risk: verdict({ premium: { state: 'ok', at, navKind: 'inav', price: 18_400, nav: 17_973.12, premium: 2.3751,
      trackingError: 0.12, limit: 2, overseas: true } }) });
    expect(timeline(sent).find((s) => s.kind === 'premium')).toEqual({ kind: 'premium', at, title: '괴리율 기록 · 경고 기준 넘음', tone: 'wait',
      lines: ['시장가 18,400원 · iNAV 17,973.12원', '괴리율 +2.38% · 추적오차 0.12% · iNAV 기준 · 경고 ±2%'] });
    const unread = intent({ risk: verdict({ premium: { state: 'none', limit: 1 } }) });
    expect(timeline(unread).find((s) => s.kind === 'premium')).toMatchObject({ title: '괴리율 기록', tone: 'plain', lines: ['NAV를 읽지 못함'] });
    // A latest NAV read outside the session is no alert, whatever the gap.
    expect(premiumText({ state: 'ok', navKind: 'nav', premium: -3.1, limit: 1 })).toEqual({ text: '−3.10%', note: '최근 NAV 기준 · 경고 ±1%', over: false });
    expect(premiumText(null)).toEqual({ text: '—', note: '', over: false });
  });

  it('names the failed checks and the broker’s code', () => {
    expect(timeline(rejectedByRisk).map((s) => [s.title, s.lines])).toEqual([['위험 검사 거절', ['계좌 가격 범위 3.1% > 2.0%']]]);
    const book = timeline(skipped)[1];
    expect(book?.title).toBe('호가 넓음 · 그날 건너뜀');
    expect(book?.lines).toEqual(['매수호가 18,310원 · 매도호가 18,350원', '스프레드 21.8bp (8틱) · 잔량 대비 3.3%', '스프레드 21.8bp > 20.0bp']);
    expect(timeline(brokerRejected).at(-1)).toMatchObject({ title: '증권사 거절', tone: 'fail', lines: ['오류 코드 paper-insufficient-holding'] });
  });
});

it('writes the evidence values in their units', () => {
  expect(evidenceText('return_069500', 0.124)).toBe('069500 12개월 +12.4%');
  expect(evidenceText('month_end', 20261130)).toBe('월말 2026-11-30');
  expect(evidenceText('surprise', -0.05)).toBe('서프라이즈 −5.0%');
  expect(evidenceText('score', 0.8123)).toBe('점수 0.81');
});

it('reads the audit rows', () => {
  expect(auditText({ id: 1, at: '', actor: 'web', action: 'halt',
    detail: { from: { mode: 'paper', halt: 'active', reason: '' }, to: { mode: 'paper', halt: 'halted', reason: '점검' } } }))
    .toEqual({ title: '정지', change: '정상 → 정지', reason: '점검' });
  expect(auditText({ id: 2, at: '', actor: 'auto', action: 'mode',
    detail: { from: { mode: 'off', halt: 'halted', reason: '' }, to: { mode: 'paper', halt: 'halted', reason: 'STOCKS_TRADING_MODE' } } }))
    .toEqual({ title: '모드', change: '꺼짐 · 정지 → 페이퍼 · 정지', reason: 'STOCKS_TRADING_MODE' });
  expect(auditText({ id: 3, at: '', actor: 'web', action: 'limit', detail: { key: 'daily_orders', from: null, to: 10 } }))
    .toEqual({ title: '한도', change: 'daily_orders 없음 → 10', reason: '' });
});

it('spans the days up to today', () => {
  expect(logSpan('2026-12-21', 7)).toEqual({ from: '2026-12-15', to: '2026-12-21' });
  expect(logSpan('2027-01-02', 3)).toEqual({ from: '2026-12-31', to: '2027-01-02' });
});
