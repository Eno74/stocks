import { describe, expect, it } from 'vitest';
import type { TradingCurvePoint, TradingIntent, TradingRiskCheck, TradingRiskVerdict, TradingStatus } from '../lib/model.ts';
import {
  auditText,
  bookRules,
  booksLines,
  checkText,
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
    expect(curveStats([point('2026-12-21', 1_000, 'start')], 1_000)).toEqual({ returnRate: null, maxDrawdown: 0, sharpe: null });
    const s = curveStats([point('2026-12-21', 1_000, 'start'), point('2026-12-21', 1_100), point('2026-12-22', 990),
      point('2026-12-23', 1_050, 'now')], 1_000);
    expect(s.returnRate).toBeCloseTo(0.05);
    expect(s.maxDrawdown).toBeCloseTo(0.1);
    // The day-end returns +10% and −10% (the latest quote is not a day's end): no mean, no Sharpe ratio to speak of.
    expect(s.sharpe).toBeCloseTo(0);
  });

  it('makes the Sharpe ratio of the day-end returns yearly', () => {
    const s = curveStats([point('2026-12-21', 1_000, 'start'), point('2026-12-21', 1_010), point('2026-12-22', 1_030.2)], 1_000);
    // Returns 1% and 2%: mean 1.5%, standard deviation 0.7071%.
    expect(s.sharpe).toBeCloseTo(0.015 / (0.01 / Math.SQRT2) * Math.sqrt(252));
  });

  it('counts a fall below the capital from the first day', () => {
    expect(curveStats([point('2026-12-21', 1_000, 'start'), point('2026-12-21', 970, 'now')], 1_000).maxDrawdown).toBeCloseTo(0.03);
  });
});

describe('yardstick', () => {
  const bench = { returnRate: 0.05, maxDrawdown: 0.08, sharpe: 1.0 };

  it('meets the bar with more return and a higher Sharpe ratio, a deeper drawdown within the limit', () => {
    const y = yardstick({ returnRate: 0.07, maxDrawdown: 0.12, sharpe: 1.2 }, bench, 0.05);
    expect(y.returnGap).toBeCloseTo(2);
    expect(y.sharpeGap).toBeCloseTo(0.2);
    expect(y.drawdownRise).toBeCloseTo(4);
    expect(y.limit).toBeCloseTo(5);
    expect(y.meets).toBe(true);
  });

  it('fails a lower Sharpe ratio or a drawdown more than the limit deeper, and waits for two days to compare', () => {
    expect(yardstick({ returnRate: 0.07, maxDrawdown: 0.06, sharpe: 0.9 }, bench, 0.05).meets).toBe(false);
    expect(yardstick({ returnRate: 0.09, maxDrawdown: 0.14, sharpe: 1.3 }, bench, 0.05).meets).toBe(false);
    expect(yardstick({ returnRate: 0.09, maxDrawdown: 0.14, sharpe: 1.3 }, bench, 0.1).meets).toBe(true);
    expect(yardstick({ returnRate: 0.01, maxDrawdown: 0, sharpe: null }, bench, 0.05).meets).toBeNull();
  });
});

describe('comparisonVerdict', () => {
  const verdict = { returnGain: 0.012, sharpeGain: 0.15, drawdownRise: 0.021, drawdownLimit: 0.05, pass: true };

  it('says what the bar decides of book B, in points, and warns of a short sample', () => {
    const short = comparisonVerdict({ days: 10, minDays: 60, enough: false, verdict, decision: 'early' });
    expect(short.decision).toBe('판단 이르다');
    expect(short.line).toBe('샤프 +0.15 · 최대 낙폭 +2.10%p(허용 +5%p)');
    expect(short.warning).toBe('표본 부족: 거래일 10일 / 최소 60일. 지금 수치는 참고만 하고 판정으로 쓰지 않습니다.');
    const enough = comparisonVerdict({ days: 60, minDays: 60, enough: true, verdict, decision: 'adopt' });
    expect(enough.decision).toBe('B 채택');
    expect(enough.line).toBe('연수익 +1.20%p · 샤프 +0.15 · 최대 낙폭 +2.10%p(허용 +5%p) → 통과');
    expect(enough.warning).toBeNull();
  });

  it('keeps book A for a lower Sharpe ratio, and has no decision for a review made under the earlier bar', () => {
    const keep = comparisonVerdict({ days: 60, minDays: 60, enough: true, decision: 'keep',
      verdict: { ...verdict, sharpeGain: -0.1, pass: false } });
    expect(keep.decision).toBe('유지');
    expect(keep.line).toBe('연수익 +1.20%p · 샤프 −0.10 · 최대 낙폭 +2.10%p(허용 +5%p) → 미통과');
    const old = comparisonVerdict({ days: 60, minDays: 126, enough: false, verdict, decision: '' });
    expect(old.decision).toBe('판정 없음');
    expect(old.pass).toBe(false);
  });
});

describe('booksLines', () => {
  it('starts both books at 0 and holds each one’s peak through its fall, from no day to a few', () => {
    expect(booksLines([])).toEqual({ labels: ['시작'], a: { values: [0], peaks: [0] }, b: { values: [0], peaks: [0] }, held: null });
    const one = booksLines([{ date: '2026-12-21', a: 0.99, b: 1.02, held: 1.5 }]);
    expect(one.held).toEqual([0, 0.5]);
    expect(one.labels).toEqual(['시작', '12-21']);
    expect(one.a.peaks).toEqual([0, 0]);
    expect(one.b.peaks.at(-1)).toBeCloseTo(0.02);
    const few = booksLines([{ date: '2026-12-21', a: 1.03, b: 1, held: 1 }, { date: '2026-12-22', a: 1.01, b: 1.01, held: null },
      { date: '2026-12-23', a: 1.04, b: 0.98, held: 1 }]);
    expect(few.held).toBeNull();
    expect(few.a.peaks.map((v) => Number(v.toFixed(4)))).toEqual([0, 0.03, 0.03, 0.04]);
    expect(few.a.values[2]).toBeCloseTo(0.01);
    expect(few.b.peaks.map((v) => Number(v.toFixed(4)))).toEqual([0, 0, 0.01, 0.01]);
  });
});

it('tells book B’s rules from its plan', () => {
  const sleeve = { cash: '', top: 0, filter: '' as const, maMonths: 0, installments: 0 };
  const plan = { round: 2, start: '2026-12-21', waiting: false, compound: true, drawdown: 0.35, dailyLoss: 0.02, sleeves: [
    { ...sleeve, id: 'dca', strategy: 'accumulate', weight: 0.7, symbols: ['X1'], installments: 1 },
    { ...sleeve, id: 'momentum', strategy: 'dual_momentum', weight: 0.3, symbols: ['X2', 'X1'], cash: 'X3', top: 1, filter: 'both' as const, maMonths: 6 },
  ] };
  expect(bookRules(plan, (s) => `이름${s}`)).toEqual([
    '이름X1 70%: 첫날부터 다 사서 계속 듭니다.',
    '모멘텀 30%: 이름X2, 이름X1 가운데 지난 12개월에 가장 많이 오른 1개를 듭니다. 이름X3보다 못 벌었거나 최근 6개월 평균보다 낮으면 그 자리는 이름X3로 쉽니다. 달마다 한 번 다시 고릅니다.',
    '번 돈과 분배금은 다시 투자하고, 매년 첫 거래일에 70/30 비중으로 다시 맞춥니다.',
    '계좌가 가장 높았던 때보다 35% 떨어지면 주문을 모두 멈추고, 소유자가 재개해야 다시 움직입니다. 하루에 2% 넘게 떨어진 날은 사지 않고 다음 거래일에 이어서 삽니다.',
  ]);
  // A book that does not reinvest tells its sleeves alone.
  expect(bookRules({ ...plan, compound: false, sleeves: [{ ...sleeve, id: 'drift', strategy: 'earnings_drift', weight: 0.05, symbols: [] }] },
    (s) => s)).toEqual(['실적 드리프트 5%.']);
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

  it('tells a sale the owner made in the app from the bot’s orders', () => {
    const hand = intent({ side: 'sell', filledQuantity: 5, quantity: 5, events: [], risk: { ...verdict(), hand: { orderId: 'x-1', filled: 8 } } });
    expect(intentOutcome(hand)).toBe('hand');
    expect(dayCounts([hand])).toEqual({ orders: 0, fills: 0 });
    expect(timeline(hand).at(-1)).toMatchObject({ title: '증권사 앱에서 직접 판매', lines: ['봇이 낸 주문이 아님 · 앱의 매도 8주 중 이 묶음 몫 5주'] });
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
        targetKind: 'quantity', target: 18, evidence: { installment: 1, goal_krw: 229_166 }, createdAt: '2026-12-21T01:05:00Z',
        note: null },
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

  it('names a check without a limit in words, and one the sleeve and the account fail alike once', () => {
    const failing = (...checks: TradingRiskCheck[]) => ({ outcome: 'reject' as const, quantity: 0, checks });
    const lines = (sleeve: TradingRiskCheck[], account: TradingRiskCheck[]) => timeline(intent({ riskPassed: false,
      risk: { ...verdict({}), outcome: 'reject', sleeve: failing(...sleeve), account: failing(...account) } }))
      .find((s) => s.kind === 'risk')?.lines;
    const halt = { check: 'halt', value: 1, limit: null, ok: false };
    const age = { check: 'quote_age', value: 41.12, limit: 10, ok: false };
    expect(lines([halt, age], [halt, age])).toEqual(['계좌가 신규 매수 정지 중이라 거절', '시세 나이 41.1초 > 10.0초']);
    expect(lines([{ ...halt, value: 2 }], [{ ...halt, value: 2 }])).toEqual(['계좌가 정지 중이라 거절']);
    expect(lines([{ check: 'capital', value: 1, limit: null, ok: false }], [])).toEqual(['묶음 운용 자금: 한도가 설정 안 됨']);
    for (const check of ['universe', 'suspended', 'buy_warning', 'session', 'order']) {
      expect(checkText({ check, value: 0, limit: null, ok: false })).toMatch(/거절$/);
    }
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
  const released = { intent: 3, sleeve: 'drift', symbol: 'ACM1', side: 'buy', currency: 'USD', quantity: 3, reason: '앱에서 확인' };
  expect(auditText({ id: 4, at: '', actor: 'web', action: 'release', detail: { ...released, filled: 2, avgPrice: 41.2, fx: 1_385 } }))
    .toEqual({ title: '결과 모르는 주문 풀기', change: 'ACM1 매수 3주 → 2주 체결 @ $41.20', reason: '앱에서 확인' });
  expect(auditText({ id: 5, at: '', actor: 'web', action: 'release', detail: { ...released, filled: 0 } }).change)
    .toBe('ACM1 매수 3주 → 체결 없음');
  expect(auditText({ id: 6, at: '', actor: 'web', action: 'release', detail: { ...released, filled: 0, ownOrders: [{ id: 'x-1' }] } }).change)
    .toBe('ACM1 매수 3주 → 체결 없음 (직접 낸 주문 1건 제외)');
  expect(auditText({ id: 7, at: '', actor: 'web', action: 'release', detail: { handSale: true, symbol: 'ACM1', currency: 'USD', avgPrice: 41.2,
    sleeves: [{ sleeve: 'core', quantity: 20 }, { sleeve: 'drift', quantity: 0.5 }], reason: '직접 팜' } }))
    .toEqual({ title: '앱에서 판 주식 적기', change: 'ACM1 core −20주 · drift −0.5주 @ $41.20', reason: '직접 팜' });
  expect(auditText({ id: 8, at: '', actor: 'auto', action: 'release', detail: { by: 'bot', notSplit: true, doubt: 3, symbol: 'ACM1', currency: 'USD',
    knownDay: '2026-12-21', known: 41.2, price: 20.5, reason: '공시에 분할이 없음', evidence: ['https://example.com/1'] } }))
    .toEqual({ title: '분할 아님으로 풀기(봇)', change: 'ACM1 $41.20 → $20.50', reason: '공시에 분할이 없음 · https://example.com/1' });
});

it('spans the days up to today', () => {
  expect(logSpan('2026-12-21', 7)).toEqual({ from: '2026-12-15', to: '2026-12-21' });
  expect(logSpan('2027-01-02', 3)).toEqual({ from: '2026-12-31', to: '2027-01-02' });
});
