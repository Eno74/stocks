import { describe, expect, it } from 'vitest';
import type { StockThesis, ThesisScore, ThesisScorecard } from './model.ts';
import {
  daysLeftText, marketToday, NEWEST_FIRST, nextThesisSort, scoreRows, sortTheses, thesisDaysLeft, thesisGap, thesisOutcomeText,
  thesisReturn,
} from './theses.ts';

function thesis(id: number, over: Partial<StockThesis> = {}): StockThesis {
  return {
    id,
    symbol: '0DEMO1',
    name: '가람전자',
    currency: 'KRW',
    direction: 'up',
    startPrice: 10000,
    startDate: '2026-11-02',
    startAt: '2026-11-02T06:30:00Z',
    targetPrice: 12000,
    deadline: '2026-12-31',
    note: '',
    createdAt: '2026-11-02T06:30:00Z',
    updatedAt: '2026-11-02T06:30:00Z',
    status: 'open',
    resolvedDate: null,
    resolvedPrice: null,
    canceledAt: null,
    latest: { date: '2026-11-27', close: 11000 },
    ...over,
  };
}

// 2026-11-29 10:00 in Seoul, 2026-11-28 20:00 in New York.
const NOW = new Date('2026-11-29T01:00:00Z');

describe('thesis measures', () => {
  it('measures the return from the start price and the move left to the target', () => {
    expect(thesisReturn(thesis(1))).toBeCloseTo(0.1);
    expect(thesisGap(thesis(1))).toBeCloseTo(12000 / 11000 - 1);
    // A down thesis needs a fall: the gap is negative.
    expect(thesisGap(thesis(2, { direction: 'down', targetPrice: 9000 }))).toBeCloseTo(9000 / 11000 - 1);
  });

  it('has no gap or days once decided, and nothing without a close', () => {
    const achieved = thesis(1, { status: 'achieved', resolvedDate: '2026-11-20', resolvedPrice: 12000 });
    expect(thesisGap(achieved)).toBeNull();
    expect(thesisDaysLeft(achieved, NOW)).toBeNull();
    expect(thesisReturn(thesis(2, { latest: null }))).toBeNull();
    expect(thesisGap(thesis(2, { latest: null }))).toBeNull();
  });

  it('counts days to the deadline on the market date of the symbol', () => {
    expect(marketToday('0DEMO1', NOW)).toBe('2026-11-29');
    expect(marketToday('ACM1', NOW)).toBe('2026-11-28');
    expect(thesisDaysLeft(thesis(1, { deadline: '2026-11-30' }), NOW)).toBe(1);
    expect(thesisDaysLeft(thesis(1, { symbol: 'ACM1', deadline: '2026-11-30' }), NOW)).toBe(2);
    expect(daysLeftText(0)).toBe('오늘');
    expect(daysLeftText(-1)).toBe('판정 대기');
  });

  it('says which close decided the thesis', () => {
    expect(thesisOutcomeText(thesis(1, { status: 'achieved', resolvedDate: '2026-11-20', resolvedPrice: 12000 })))
      .toBe('2026-11-20 종가 12,000원에 달성');
    expect(thesisOutcomeText(thesis(1, { status: 'expired', resolvedDate: '2026-12-31', resolvedPrice: 11500 })))
      .toBe('2026-12-31 종가 11,500원에서 기한 만료');
    expect(thesisOutcomeText(thesis(1, { status: 'expired' }))).toBe('기한 2026-12-31까지 거래일 없이 만료');
    // 2026-11-10 23:00 UTC is already 11-11 in Korea.
    expect(thesisOutcomeText(thesis(1, { status: 'canceled', canceledAt: '2026-11-10T23:00:00Z' }))).toBe('2026-11-11 취소');
    expect(thesisOutcomeText(thesis(1))).toBe('2026-11-27 종가 11,000원 기준');
  });
});

describe('thesis sort', () => {
  // Newest first, as the server sends them.
  const list = [
    thesis(5, { latest: { date: '2026-11-27', close: 11900 }, deadline: '2027-03-31' }),
    thesis(4, { status: 'canceled', canceledAt: '2026-11-10T00:00:00Z' }),
    thesis(3, { latest: null, deadline: '2026-12-05' }),
    thesis(2, { status: 'achieved', resolvedDate: '2026-11-20', resolvedPrice: 12000, latest: { date: '2026-11-27', close: 12500 } }),
    thesis(1, { latest: { date: '2026-11-27', close: 9000 }, deadline: '2026-12-15' }),
  ];
  const ids = (sorted: StockThesis[]) => sorted.map((t) => t.id);

  it('keeps the newest first by default and cycles a column through both orders', () => {
    expect(ids(sortTheses(list, NEWEST_FIRST, NOW))).toEqual([5, 4, 3, 2, 1]);
    const first = nextThesisSort(NEWEST_FIRST, 'return');
    expect(nextThesisSort(nextThesisSort(first, 'return'), 'return')).toEqual(NEWEST_FIRST);
  });

  it('sorts by status, then the server order', () => {
    expect(ids(sortTheses(list, { key: 'status', reversed: false }, NOW))).toEqual([5, 3, 1, 2, 4]);
  });

  it('puts the highest return first and rows without a close last either way', () => {
    expect(ids(sortTheses(list, { key: 'return', reversed: false }, NOW))).toEqual([2, 5, 4, 1, 3]);
    expect(ids(sortTheses(list, { key: 'return', reversed: true }, NOW))).toEqual([1, 4, 5, 2, 3]);
  });

  it('puts the thesis closest to its target first, and the fewest days left first', () => {
    expect(ids(sortTheses(list, { key: 'gap', reversed: false }, NOW))).toEqual([5, 1, 4, 3, 2]);
    expect(ids(sortTheses(list, { key: 'days', reversed: false }, NOW))).toEqual([3, 1, 5, 4, 2]);
  });
});

describe('thesis scorecard rows', () => {
  const score = (judged: number): ThesisScore => ({
    judged, achieved: 0, hitRate: null, measured: 0, meanReturn: null, indexed: 0, meanIndex: null, meanExcess: null, beat: 0,
  });
  const card = (total: number, recent: number): ThesisScorecard => ({
    total: score(total),
    recent: score(recent),
    directions: [{ key: 'up', ...score(0) }, { key: 'down', ...score(total) }],
    terms: [{ key: '1m', ...score(1) }, { key: '3m', ...score(0) }, { key: '6m', ...score(total - 1) }, { key: '1y', ...score(0) }, { key: 'long', ...score(0) }],
    months: [],
    open: 0,
    canceled: 0,
  });
  const labels = (c: ThesisScorecard) => scoreRows(c).map((r) => r.label);

  it('lists the groups with a judged thesis', () => {
    expect(labels(card(3, 3))).toEqual(['전체', '하락 가설', '기한 1개월 이내', '기한 3~6개월']);
  });

  it('adds the newest decisions when they are fewer than all', () => {
    expect(labels(card(12, 10)).slice(0, 3)).toEqual(['전체', '최근 10건', '하락 가설']);
  });
});
