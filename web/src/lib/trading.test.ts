import { afterEach, describe, expect, it, vi } from 'vitest';
import type { TradingStatus } from './model.ts';
import {
  bookHandSale,
  getHandSales,
  getReleaseOrders,
  getTradingAccount,
  getTradingLog,
  getTradingPerformance,
  getTradingStatus,
  haltTrading,
  isTradingStatus,
  modeLabel,
  modeShort,
  reasonLabel,
  releaseOrder,
  resumeTrading,
  sp500Label,
  tradingFailure,
} from './trading.ts';

afterEach(() => {
  vi.unstubAllGlobals();
});

// Made-up values throughout.
const state = { mode: 'paper', halt: 'halted', reason: 'feed_down', changedAt: '2026-12-21T01:00:00Z', changedBy: 'auto' } as const;
const status: TradingStatus = {
  ...state, engineMode: 'paper', running: true, reconciled: true, tradingDay: '2026-12-21', quotesAt: null, usdKrw: null,
  account: { capital: null, cash: null, invested: 0, value: null, realized: 0, dividends: 0, unrealized: null, dayPnl: null, drawdown: null,
    ordersToday: 0 },
  sleeves: [], recentIntents: [], stuckIntents: [], alerts: { on: false, haltFailures: 0 }, sp500: { weight: null, value: null, parts: [] },
  outlook: null, trialOutlook: null,
};

/** Answers /api/auth/me with a session and the trading route with answer, recording the trading request. */
function server(answer: () => Response) {
  const calls: { path: string; init: RequestInit | undefined }[] = [];
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input);
    if (path === '/api/auth/me') return Response.json({ id: 1, email: 'a@example.com', csrf: 'made-up-csrf' });
    calls.push({ path, init });
    return answer();
  }));
  return calls;
}

describe('trading requests', () => {
  it('reads the status and refuses another shape', async () => {
    server(() => Response.json(status));
    expect((await getTradingStatus()).halt).toBe('halted');
    server(() => Response.json({ ...status, halt: 'stopped' }));
    await expect(getTradingStatus()).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
  });

  it('reads the log of a span, an intent without events as well', async () => {
    const calls = server(() => Response.json({ from: '2026-12-15', to: '2026-12-21', audit: [], dividends: [],
      intents: [{ id: 2, state: 'rejected' }, { id: 1, state: 'filled', events: [] }] }));
    expect((await getTradingLog('2026-12-15', '2026-12-21')).intents).toHaveLength(2);
    expect(calls[0]?.path).toBe('/api/trading/log?from=2026-12-15&to=2026-12-21');
    server(() => Response.json({ from: '2026-12-15', to: '2026-12-21', audit: [], dividends: [], intents: [{ id: 1, events: {} }] }));
    await expect(getTradingLog('2026-12-15', '2026-12-21')).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
  });

  it('reads the performance before the start and after it', async () => {
    const bar = { minDays: 60, drawdownRise: 0.05 };
    server(() => Response.json({ start: null, account: null, sleeves: [], benchmark: null, comparison: null, trial: null, bar }));
    expect((await getTradingPerformance()).account).toBeNull();
    const curve = { capital: 5_000_000, points: [{ date: '2026-12-21', kind: 'start', equity: 5_000_000 }] };
    const book = { halt: 'active', return: 0.01, cagr: 0.3, maxDrawdown: 0.004, volatility: 0.06, sharpe: 1.2, sortino: 1.8, calmar: 75,
      turnover: 0.4, orders: 3 };
    const verdict = { returnGain: 0, sharpeGain: 0, drawdownRise: 0, drawdownLimit: 0.05, pass: false };
    const comparison = { from: '2026-12-21', to: '2026-12-22', days: 2, minDays: 60, enough: false, trial: 'ewma/1',
      a: { ...book, book: 'A' }, b: { ...book, book: 'B' }, held: { ...book, symbol: '0DTF01', versusA: verdict, versusB: verdict },
      verdict, decision: 'early',
      curve: [{ date: '2026-12-21', a: 1.004, b: 0.998, held: 1.001 }, { date: '2026-12-22', a: 1.01, b: 1.01, held: null }] };
    const trial = { round: 2, start: '2026-12-21', waiting: false, compound: true, drawdown: 0.35, dailyLoss: 0.02,
      sleeves: [{ id: 'dca', strategy: 'accumulate', weight: 0.7, symbols: ['0DTF01'], cash: '', top: 0, filter: '', maMonths: 0,
        installments: 1 }] };
    server(() => Response.json({ start: '2026-12-21', account: curve, sleeves: [{ ...curve, id: 'dca' }],
      benchmark: { symbol: '0DTF01', baseDate: '2026-12-18', baseClose: 21_000, points: curve.points }, comparison, trial, bar }));
    const read = await getTradingPerformance();
    expect(read.benchmark?.symbol).toBe('0DTF01');
    expect(read.comparison?.b.book).toBe('B');
    expect(read.trial?.sleeves[0]?.installments).toBe(1);
    server(() => Response.json({ start: '2026-12-21', account: { ...curve, points: [{ date: '2026-12-21', kind: 'later', equity: 1 }] },
      sleeves: [], benchmark: null, comparison: null, trial: null, bar }));
    await expect(getTradingPerformance()).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
    // A comparison whose books are swapped is not one.
    server(() => Response.json({ start: '2026-12-21', account: curve, sleeves: [], benchmark: null,
      comparison: { ...comparison, a: comparison.b }, trial, bar }));
    await expect(getTradingPerformance()).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
  });

  it('reads the real account, or why it is not read', async () => {
    const money = { krw: 0, usd: 0 };
    const account = { at: '2026-12-21T05:00:00Z', usdkrw: null, cost: money, value: money, pnl: money, dayPnl: money, pnlRate: 0, dayRate: 0,
      positions: [{ symbol: 'A00001', name: '가상전자', market: 'KR', currency: 'KRW', quantity: 1, avgPrice: 1, price: 1, cost: 1,
        value: 1, pnl: 0, pnlRate: 0, dayPnl: 0, dayRate: 0 }] };
    server(() => Response.json(account));
    expect(await getTradingAccount()).toEqual({ account });
    server(() => Response.json({ ...account, positions: [{ ...account.positions[0], currency: 'USD' }] }));
    await expect(getTradingAccount()).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
    const refusal = (status: number, reason: string) => () =>
      new Response(`${reason}\n`, { status, headers: { 'Content-Type': 'text/plain; charset=utf-8' } });
    server(refusal(503, 'toss account not configured'));
    expect(await getTradingAccount()).toEqual({ missing: 'keys' });
    server(refusal(503, 'toss account not found: set TOSS_ACCOUNT_SEQ'));
    expect(await getTradingAccount()).toEqual({ missing: 'account' });
    server(refusal(502, 'toss holdings unavailable'));
    await expect(getTradingAccount()).rejects.toThrow('토스에서 잔고를 읽지 못했습니다.');
  });

  it('halts with the reason and the CSRF token', async () => {
    const calls = server(() => Response.json({ changed: true, state }));
    expect(await haltTrading('점검')).toEqual({ changed: true, state });
    const sent = calls[0];
    expect(sent?.path).toBe('/api/trading/halt');
    expect(sent?.init?.method).toBe('POST');
    expect(JSON.parse(String(sent?.init?.body))).toEqual({ reason: '점검' });
    const headers = sent?.init?.headers as Record<string, string> | undefined;
    expect(headers?.['X-CSRF-Token']).toBe('made-up-csrf');
  });

  it('resumes only with the confirmation and the reason', async () => {
    const calls = server(() => Response.json({ changed: true, state }));
    await resumeTrading('점검 끝');
    expect(calls[0]?.path).toBe('/api/trading/resume');
    expect(JSON.parse(String(calls[0]?.init?.body))).toEqual({ reason: '점검 끝', confirm: true });
  });

  it('releases a stuck order with the outcome, the reason and the confirmation', async () => {
    const calls = server(() => Response.json({ intent: { id: 3, state: 'canceled' }, short: true }));
    expect(await releaseOrder(3, { filledQuantity: 8, avgPrice: 10.25, fx: 1_390, ownOrders: ['x-1'] }, '앱에서 확인')).toEqual({ short: true });
    expect(calls[0]?.path).toBe('/api/trading/release');
    expect(calls[0]?.init?.method).toBe('POST');
    expect(JSON.parse(String(calls[0]?.init?.body)))
      .toEqual({ intentId: 3, filledQuantity: 8, avgPrice: 10.25, fx: 1_390, ownOrders: ['x-1'], reason: '앱에서 확인', confirm: true });
  });

  it('reads the broker’s orders beside a stuck one and the sales made in the app', async () => {
    const order = { id: 'x-1', at: '2026-12-21T02:00:00Z', quantity: 20, filledQuantity: 20, avgPrice: 9_000 };
    const calls = server(() => Response.json({ orders: [{ ...order, maybe: false, why: 'price' }] }));
    expect((await getReleaseOrders(3))[0]?.why).toBe('price');
    expect(calls[0]?.path).toBe('/api/trading/release?intentId=3');
    server(() => Response.json({ orders: [{ ...order, maybe: false, why: 'bot' }] }));
    expect((await getReleaseOrders(3))[0]?.why).toBe('bot');
    server(() => Response.json({ orders: [order] }));
    await expect(getReleaseOrders(3)).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
    const sleeves = [{ sleeve: 'core', quantity: 20 }];
    const symbol = { symbol: '0DTF04', market: 'KR', currency: 'KRW', ledger: 20, broker: 0, short: 20, unexplained: 0, sleeves,
      orders: [{ ...order, sleeves }], blocked: '' };
    server(() => Response.json({ symbols: [symbol] }));
    expect((await getHandSales())[0]?.orders[0]?.sleeves).toEqual(sleeves);
    server(() => Response.json({ symbols: [{ ...symbol, orders: [order] }] }));
    await expect(getHandSales()).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
    const sent = server(() => Response.json({ reconciled: false }));
    expect(await bookHandSale({ symbol: '0DTF04', orderId: 'x-1', sleeves }, '직접 팜')).toEqual({ reconciled: false });
    expect(sent[0]?.path).toBe('/api/trading/hand-sales');
    expect(JSON.parse(String(sent[0]?.init?.body))).toEqual({ symbol: '0DTF04', orderId: 'x-1', sleeves, reason: '직접 팜', confirm: true });
  });

  it('shows the server’s own words for a release it refused', async () => {
    const refusal = (code: number, text: string) => () =>
      new Response(`${text}\n`, { status: code, headers: { 'Content-Type': 'text/plain; charset=utf-8' } });
    const failed = async () => tradingFailure(await releaseOrder(3, { filledQuantity: 0 }, '확인').catch((err: unknown) => err), 'release');
    server(refusal(409, '이 종목의 주문이 증권사에 아직 서 있습니다.'));
    expect(await failed()).toEqual({ message: '이 종목의 주문이 증권사에 아직 서 있습니다.', reason: null });
    server(refusal(503, 'auto-trading is off'));
    expect((await failed()).message).toContain('꺼져 있습니다');
  });

  it('sends a write again once with a fresh CSRF token after the server refused the token', async () => {
    let tokens = 0;
    const sent: (string | undefined)[] = [];
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) === '/api/auth/me') {
        tokens += 1;
        return Response.json({ id: 1, email: 'a@example.com', csrf: `made-up-csrf-${tokens}` });
      }
      const csrf = (init?.headers as Record<string, string> | undefined)?.['X-CSRF-Token'];
      sent.push(csrf);
      // The server restarted: only the token it issued last is its own.
      return csrf === `made-up-csrf-${tokens}`
        ? Response.json({ changed: true, state })
        : new Response('missing or wrong CSRF token\n', { status: 403, headers: { 'Content-Type': 'text/plain; charset=utf-8' } });
    }));
    expect((await haltTrading('점검')).changed).toBe(true);
    // The earlier tests left the token of another server in memory.
    expect(sent).toEqual(['made-up-csrf', 'made-up-csrf-1']);
  });

  it('does not repeat a write the server refused for its CSRF token twice', async () => {
    const calls = server(() => new Response('missing or wrong CSRF token\n', { status: 403, headers: { 'Content-Type': 'text/plain; charset=utf-8' } }));
    const failure = tradingFailure(await resumeTrading('점검').catch((err: unknown) => err), 'resume');
    expect(calls).toHaveLength(2);
    expect(failure.reason).toBe('missing or wrong CSRF token');
  });

  it('keeps no body that is not plain text, and names a resume before the reconciliation', async () => {
    server(() => new Response('<html>proxy</html>', { status: 409, headers: { 'Content-Type': 'text/html' } }));
    const failure = tradingFailure(await resumeTrading('').catch((err: unknown) => err), 'resume');
    expect(failure.reason).toBeNull();
    expect(failure.message).toContain('대사');
  });
});

describe('trading words', () => {
  it('names an automatic trigger and keeps the owner words', () => {
    expect(reasonLabel(state)).toBe('시세 연결 끊김');
    expect(reasonLabel({ ...state, changedBy: 'discord', reason: 'feed_down' })).toBe('feed_down');
    expect(reasonLabel({ ...state, reason: 'daily_stale_cleared' })).toBe('일봉 수집 회복(자동 해제)');
  });

  it('says what the engine may do', () => {
    expect(modeLabel(status)).toBe('페이퍼 · 실주문 잠김');
    expect(modeLabel({ ...status, running: false, engineMode: 'off' })).toBe('꺼짐');
    expect(modeLabel({ ...status, engineMode: 'live', mode: 'paper' })).toBe('실주문 허용 전');
    expect(modeLabel({ ...status, engineMode: 'live', mode: 'live' })).toBe('실주문');
    expect(modeShort(status)).toBe('페이퍼');
    expect(modeShort({ ...status, engineMode: 'live', mode: 'paper' })).toBe('실주문 대기');
  });

  it('sums up the S&P 500 exposure', () => {
    const none = new Map<string, string>();
    expect(sp500Label(status.sp500, none)).toBeNull();
    expect(sp500Label({ weight: 0, value: 0, parts: [] }, none)).toBe('계좌의 0.0%');
    expect(sp500Label({
      weight: 0.6234, value: 3_117_000, parts: [
        { symbol: '9X0001', index: 'S&P 500', value: 2_750_000, weight: 0.55 },
        { symbol: '9X0002', index: 'NASDAQ-100', value: 367_000, weight: 0.0734 },
      ],
    }, new Map([['9X0001', '가람 미국대형주']]))).toBe('계좌의 62.3% (가람 미국대형주(9X0001) 55.0% · 9X0002 NASDAQ-100 7.3%)');
    expect(sp500Label({ weight: null, value: null, parts: [{ symbol: '9X0001', index: 'S&P 500', value: null, weight: null }] }, none))
      .toBe('시세 없음 (9X0001 시세 없음)');
  });

  it('checks the status fields the page reads', () => {
    expect(isTradingStatus(status)).toBe(true);
    expect(isTradingStatus({ ...status, running: 'yes' })).toBe(false);
    const stuck = { id: 3, symbol: '0DTF03', sleeve: 'momentum', side: 'buy', currency: 'KRW', quantity: 4, limitPrice: 36_850,
      createdAt: '2026-12-21T01:00:00Z' };
    expect(isTradingStatus({ ...status, stuckIntents: [stuck] })).toBe(true);
    expect(isTradingStatus({ ...status, stuckIntents: [{ ...stuck, quantity: '4' }] })).toBe(false);
  });
});
