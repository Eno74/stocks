import { expect, it } from 'vitest';
import { STOCK_SUBS, stocksHash, stocksMenuOf, stocksViewOf } from './route.ts';

it('reads each tab back from its hash', () => {
  expect(stocksViewOf(stocksHash('home'))).toEqual({ tab: 'home', symbol: null, sub: 'overview' });
  expect(stocksViewOf(stocksHash('schedule'))).toEqual({ tab: 'schedule', symbol: null, sub: 'overview' });
  expect(stocksViewOf(stocksHash('stock'))).toEqual({ tab: 'stock', symbol: null, sub: 'overview' });
  expect(stocksViewOf(stocksHash('stock', '005930'))).toEqual({ tab: 'stock', symbol: '005930', sub: 'overview' });
  expect(stocksViewOf(stocksHash('stock', 'BRK.B'))).toEqual({ tab: 'stock', symbol: 'BRK.B', sub: 'overview' });
});

it('reads each sub-tab back from its hash', () => {
  for (const sub of STOCK_SUBS) {
    expect(stocksViewOf(stocksHash('stock', '005930', sub))).toEqual({ tab: 'stock', symbol: '005930', sub });
  }
  expect(stocksHash('stock', '005930', 'value')).toBe('#/stock/005930/value');
  // Without a symbol there is no sub-tab to keep.
  expect(stocksHash('stock', null, 'value')).toBe('#/stock');
});

it('opens links made before the sub-tabs on the overview', () => {
  expect(stocksHash('stock', '005930', 'overview')).toBe('#/stock/005930');
  for (const hash of ['#/stock/005930', '#/stock/005930/', '#/stock/005930/chart', '#/stock/005930/overview/x']) {
    expect(stocksViewOf(hash)).toEqual({ tab: 'stock', symbol: '005930', sub: 'overview' });
  }
});

it('marks the menu item of a hash entered directly', () => {
  expect(stocksMenuOf(stocksViewOf('#/'))).toBe('home');
  expect(stocksMenuOf(stocksViewOf('#/schedule'))).toBe('schedule');
  expect(stocksMenuOf(stocksViewOf('#/stock/005930'))).toBe('stock');
  expect(stocksMenuOf(stocksViewOf('#/stock/005930/value'))).toBe('stock');
  expect(stocksMenuOf(stocksViewOf('#/stock/005930/filings'))).toBe('filings');
  // Without a symbol there is no filings sub-tab, so the stock item stays current.
  expect(stocksMenuOf(stocksViewOf('#/stock'))).toBe('stock');
});

it('keeps a symbol with reserved characters in one hash segment', () => {
  const hash = stocksHash('stock', 'A/B C');
  expect(hash).toBe('#/stock/A%2FB%20C');
  expect(stocksViewOf(hash)).toEqual({ tab: 'stock', symbol: 'A/B C', sub: 'overview' });
  expect(stocksViewOf(stocksHash('stock', 'A/B C', 'flows'))).toEqual({ tab: 'stock', symbol: 'A/B C', sub: 'flows' });
});

it('falls back to home for anything it does not know', () => {
  for (const hash of ['', '#', '#/unknown', '#/stocks/schedule', '#stock/005930', '#/schedules']) {
    expect(stocksViewOf(hash)).toEqual({ tab: 'home', symbol: null, sub: 'overview' });
  }
  // A malformed escape opens the stock tab without a symbol instead of throwing.
  expect(stocksViewOf('#/stock/%E0%A4%A')).toEqual({ tab: 'stock', symbol: null, sub: 'overview' });
});
