import { expect, it } from 'vitest';
import { stocksHash, stocksViewOf } from './route.ts';

it('reads each tab back from its hash', () => {
  expect(stocksViewOf(stocksHash('home'))).toEqual({ tab: 'home', symbol: null });
  expect(stocksViewOf(stocksHash('schedule'))).toEqual({ tab: 'schedule', symbol: null });
  expect(stocksViewOf(stocksHash('stock'))).toEqual({ tab: 'stock', symbol: null });
  expect(stocksViewOf(stocksHash('stock', '005930'))).toEqual({ tab: 'stock', symbol: '005930' });
  expect(stocksViewOf(stocksHash('stock', 'BRK.B'))).toEqual({ tab: 'stock', symbol: 'BRK.B' });
});

it('keeps a symbol with reserved characters in one hash segment', () => {
  const hash = stocksHash('stock', 'A/B C');
  expect(hash).toBe('#/stock/A%2FB%20C');
  expect(stocksViewOf(hash)).toEqual({ tab: 'stock', symbol: 'A/B C' });
});

it('falls back to home for anything it does not know', () => {
  for (const hash of ['', '#', '#/unknown', '#/stocks/schedule', '#stock/005930', '#/schedules']) {
    expect(stocksViewOf(hash)).toEqual({ tab: 'home', symbol: null });
  }
  // A malformed escape opens the stock tab without a symbol instead of throwing.
  expect(stocksViewOf('#/stock/%E0%A4%A')).toEqual({ tab: 'stock', symbol: null });
});
