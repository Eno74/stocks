import { afterEach, expect, it, vi } from 'vitest';
import { getWeeklyReviews } from './api.ts';
import type { WeeklyReview, WeeklySchedule, WeeklyTrading } from './model.ts';
import { benchmarkGap, countsText, scheduleItems, weekdayDate, weeklyRate, weeklyShare, weekRange } from './weeklyReview.ts';

afterEach(() => {
  vi.unstubAllGlobals();
});

const trading: WeeklyTrading = {
  running: true, mode: 'paper', sleeves: [{ id: 'dca', return: 0.0063, drawdown: 0.0041 }],
  account: { id: '', return: 0.0041, drawdown: 0.0032 }, benchmark: 0.0068, sp500: 0.512,
  orders: [{ reason: '체결', count: 4 }, { reason: '취소', count: 1 }], held: [], rejected: [{ reason: '가격 범위', count: 2 }], halts: [],
  ab: null,
};

const item = (date: string, title: string) => ({ date, time: null, market: 'KR' as const, title, symbol: null, estimated: false });

const schedule: WeeklySchedule = {
  from: '2026-12-21', to: '2026-12-27',
  earnings: [{ ...item('2026-12-23', '가람전자'), time: '장 후', symbol: '0DEMO1' }],
  indicators: [{ ...item('2026-12-23', '미국 CPI (11월)'), market: 'US', time: '22:30' }],
  closures: [item('2026-12-25', '국내 증시 휴장')],
  expiries: [item('2026-12-22', '국내 옵션 만기')],
  rebalances: [item('2026-12-22', '코스피200 정기변경 종가 반영(12/23 적용)')],
  distributions: [{ ...item('2026-12-21', '가람 미국대형주 분배락'), symbol: '0DTF01', estimated: true }],
};

const review: WeeklyReview = {
  week: '2026-12-14', to: '2026-12-20', trading, schedule,
  theses: { achieved: 1, missed: 1, canceled: 0, judged: 9, hitRate: 0.44, misses: [
    { symbol: '0DEMO3', name: '다온바이오', currency: 'KRW', direction: 'up', start: 41200, target: 46000, deadline: '2026-12-18', date: '2026-12-18', close: 42850 },
  ] },
  createdAt: '2026-12-20T11:00:00Z', late: false, sentAt: '2026-12-20T11:01:00Z',
  ai: { status: 'ok', model: 'deepseek-flash', lines: ['계좌는 조금 올랐습니다.'], costKrw: 0.83 },
};

it('writes the week and its rates as the page does', () => {
  expect(weekRange('2026-12-28', '2027-01-03')).toBe('12/28–1/3');
  expect(weeklyRate(0.0041)).toBe('+0.41%');
  expect(weeklyRate(-0.0114)).toBe('−1.14%');
  expect(weeklyRate(null)).toBe('—');
  expect(weeklyShare(0.512)).toBe('51.2%');
  expect(weeklyShare(0.0032, 2)).toBe('0.32%');
  // The account less the S&P 500 held as it is, in points; nothing without the benchmark.
  expect(benchmarkGap(trading)).toBe('계좌 −0.3%p');
  expect(benchmarkGap({ ...trading, benchmark: null })).toBe('');
  expect(countsText(trading.orders)).toBe('체결 4 · 취소 1');
  expect(countsText([])).toBe('없음');
  expect(weekdayDate('2026-12-22')).toBe('12/22(화)');
});

it('lists next week by date, closures before the rest of a day', () => {
  expect(scheduleItems(schedule).map((e) => `${e.date} ${e.kind} ${e.title}`)).toEqual([
    '2026-12-21 ETF 가람 미국대형주 분배락',
    '2026-12-22 만기 국내 옵션 만기',
    '2026-12-22 지수 코스피200 정기변경 종가 반영(12/23 적용)',
    '2026-12-23 지표 미국 CPI (11월)',
    '2026-12-23 실적 가람전자',
    '2026-12-25 휴장 국내 증시 휴장',
  ]);
});

it('reads the weekly reviews and refuses a review without its AI status', async () => {
  const body = { on: true, time: '20:00', discord: true, ai: true, budgetKrw: 1000, monthCostKrw: 0.83, items: [review] };
  vi.stubGlobal('fetch', vi.fn(async () => Response.json(body)));
  expect(await getWeeklyReviews()).toEqual(body);
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...body, items: [{ ...review, ai: { ...review.ai, status: 'maybe' } }] })));
  await expect(getWeeklyReviews()).rejects.toThrow('서버 응답의 형식이 올바르지 않습니다.');
  // A review whose ledger was not read has no trading part.
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ ...body, items: [{ ...review, trading: null }] })));
  expect((await getWeeklyReviews()).items[0]?.trading).toBeNull();
});
