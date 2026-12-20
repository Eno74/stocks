import { expect, it } from 'vitest';
import {
  barMove,
  byDay,
  consensusEntries,
  dayLabel,
  digestCovering,
  type FeedItem,
  filingEntries,
  isNewItem,
  matchesFilter,
  newsEntries,
  priceWindow,
  recentFilingKey,
  sortFeed,
  withinDays,
} from './filingFeed.ts';
import type { ConsensusChange, StockCandle, StockConsensus, StockDisclosure, StockFilingDigest } from './model.ts';

const filing = (over: Partial<StockDisclosure>): StockDisclosure => ({
  id: 'dart:1', date: '2026-12-18', at: null, kind: 'current', title: '단일판매ㆍ공급계약체결', form: '', url: null,
  estimated: false, timing: null, source: 'dart', important: false, ...over,
});

const consensus = (changes: ConsensusChange[]): StockConsensus => ({
  symbol: '0DEMO1', currency: 'KRW', configured: true, covered: true, latest: null, epsHistory: [], changes,
});

it('lists filed entries only: no projected or announced releases and nothing after today', () => {
  const items = filingEntries('0DEMO1', [
    filing({ id: 'a' }),
    filing({ id: 'b', estimated: true, kind: 'earnings' }),
    filing({ id: 'c', source: 'alphavantage', kind: 'earnings', date: '2026-12-18' }),
    filing({ id: 'd', date: '2026-12-19' }),
  ], '2026-12-18');
  expect(items.map((i) => i.key)).toEqual(['filing:0DEMO1:a']);
});

it('makes one report per broker and date, and one consensus entry per date', () => {
  const items = consensusEntries('0DEMO1', consensus([
    { date: '2026-12-11', broker: '가상증권', direction: 'up', field: 'target', from: 26000, to: 28000 },
    { date: '2026-12-11', broker: '가상증권', direction: 'up', field: 'opinion', from: 'hold', to: 'buy' },
    { date: '2026-12-11', broker: '나래투자', direction: 'down', field: 'target', from: 26000, to: 25500 },
    { date: '2026-12-11', broker: null, direction: 'up', field: 'target', from: 26600, to: 27300 },
    { date: '2026-12-11', broker: null, direction: 'up', field: 'eps', from: 2000, to: 2100 },
  ]));
  expect(items.map((i) => [i.kind, i.key, i.changes.length])).toEqual([
    ['report', 'report:0DEMO1:2026-12-11:가상증권', 2],
    ['report', 'report:0DEMO1:2026-12-11:나래투자', 1],
    ['consensus', 'consensus:0DEMO1:2026-12-11', 2],
  ]);
  expect(items[0]?.title).toBe('목표주가 26,000원에서 28,000원, 투자의견 중립에서 매수');
  expect(items[2]?.title).toBe('평균 목표주가 26,600원에서 27,300원, 12개월 EPS 추정치 2,000원에서 2,100원');
});

it('opens a home row of 새 공시·리포트 on the entry the feed has for it', () => {
  const entry = filingEntries('0DEMO1', [filing({ id: 'dart:9' })], '2026-12-18')[0];
  expect(recentFilingKey({ symbol: '0DEMO1', name: '가람전자', date: '2026-12-18', filing: filing({ id: 'dart:9' }), report: null, changes: 0 }))
    .toBe(entry?.key);
  const change: ConsensusChange = { date: '2026-12-11', broker: '가상증권', direction: 'up', field: 'target', from: 26000, to: 28000 };
  const report = consensusEntries('0DEMO1', consensus([change]))[0];
  expect(recentFilingKey({ symbol: '0DEMO1', name: '가람전자', date: '2026-12-11', filing: null, report: change, changes: 2 }))
    .toBe(report?.key);
});

it('dates news in Seoul and sorts newest first, timed entries first within a day', () => {
  const news = newsEntries([
    { id: 'n1', symbol: '0DEMO1', name: '가람전자', title: '가람전자 설비 투자', press: '누리일보', at: '2026-12-17T22:30:00Z' },
  ]);
  expect(news[0]?.date).toBe('2026-12-18');
  const sorted = sortFeed([
    ...filingEntries('0DEMO1', [filing({ id: 'old', date: '2026-12-11' }), filing({ id: 'new' })], '2026-12-18'),
    ...news,
  ]);
  expect(sorted.map((i) => i.key)).toEqual(['news:0DEMO1:n1', 'filing:0DEMO1:new', 'filing:0DEMO1:old']);
  expect(byDay(sorted).map((d) => [d.date, d.items.length])).toEqual([['2026-12-18', 2], ['2026-12-11', 1]]);
});

it('filters by kind of entry or of filing, period and newness', () => {
  const [ownership] = filingEntries('0DEMO1', [filing({ kind: 'ownership', date: '2026-12-12' })], '2026-12-18');
  const item = ownership as FeedItem;
  expect(matchesFilter(item, 'all')).toBe(true);
  expect(matchesFilter(item, 'filing')).toBe(true);
  expect(matchesFilter(item, 'ownership')).toBe(true);
  expect(matchesFilter(item, 'current')).toBe(false);
  expect(matchesFilter(item, 'report')).toBe(false);
  // Seven days today included: the 12th is new on the 18th, not on the 19th.
  expect(withinDays(item, '2026-12-18', 7)).toBe(true);
  expect(isNewItem(item, '2026-12-18')).toBe(true);
  expect(isNewItem(item, '2026-12-19')).toBe(false);
  expect(isNewItem({ ...item, kind: 'news', filing: null }, '2026-12-18')).toBe(false);
});

it('labels a day with its weekday, and the year outside this one', () => {
  expect(dayLabel('2026-12-18', '2026-12-21')).toBe('12월 18일 금요일');
  expect(dayLabel('2025-12-31', '2026-01-02')).toBe('2025년 12월 31일 수요일');
});

it('finds the summary that read a filing', () => {
  const digest = (date: string, ids: string[]): StockFilingDigest => ({
    date, createdAt: `${date}T08:00:00+09:00`, model: 'demo', lines: [],
    filings: ids.map((id) => ({ id, date, title: '', form: '', url: null })),
  });
  const newest = digest('2026-12-19', ['a', 'b']);
  expect(digestCovering([newest, digest('2026-12-12', ['c'])], 'b')).toBe(newest);
  expect(digestCovering([newest], 'z')).toBeNull();
});

it('takes the price window from the first bar on or after the date', () => {
  const candles: StockCandle[] = ['2026-12-14', '2026-12-15', '2026-12-16', '2026-12-17', '2026-12-18', '2026-12-21']
    .map((date, i) => ({ date, open: 100, high: 110, low: 90, close: 100 + i, volume: i === 5 ? 300 : 100 }));
  // A Saturday filing meets the next Monday's bar.
  expect(priceWindow(candles, '2026-12-19', 2, 1)).toEqual({ bars: candles.slice(3), at: 2 });
  expect(priceWindow(candles, '2026-12-22', 2, 1)).toEqual({ bars: candles.slice(3), at: null });
  const move = barMove(candles, 5);
  expect(move?.date).toBe('2026-12-21');
  expect(move?.change).toBeCloseTo(105 / 104 * 100 - 100);
  expect(move?.volumeRatio).toBe(3);
  // Fewer than five bars before: no volume ratio; the first bar has no move.
  expect(barMove(candles, 2)?.volumeRatio).toBeNull();
  expect(barMove(candles, 0)).toBeNull();
});
