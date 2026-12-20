import { expect, it } from 'vitest';
import { filingsHash, STOCK_SUBS, stocksHash, stocksViewOf, TRADING_SUBS, tradingHash } from './route.ts';

const view = (tab: string, symbol: string | null, sub = 'overview', item: string | null = null, trading = 'account') =>
  ({ tab, symbol, sub, item, trading });

it('reads each tab back from its hash', () => {
  expect(stocksViewOf(stocksHash('home'))).toEqual(view('home', null));
  expect(stocksViewOf(stocksHash('schedule'))).toEqual(view('schedule', null));
  expect(stocksHash('review')).toBe('#/review');
  expect(stocksViewOf('#/review')).toEqual(view('review', null));
  expect(stocksHash('tax')).toBe('#/tax');
  expect(stocksViewOf('#/tax/anything')).toEqual(view('tax', null));
  expect(stocksViewOf(stocksHash('stock'))).toEqual(view('stock', null));
  expect(stocksViewOf(stocksHash('stock', '005930'))).toEqual(view('stock', '005930'));
  expect(stocksViewOf(stocksHash('stock', 'BRK.B'))).toEqual(view('stock', 'BRK.B'));
});

it('reads each sub-tab back from its hash', () => {
  for (const sub of STOCK_SUBS) {
    expect(stocksViewOf(stocksHash('stock', '005930', sub))).toEqual(view('stock', '005930', sub));
  }
  expect(stocksHash('stock', '005930', 'value')).toBe('#/stock/005930/value');
  // Without a symbol there is no sub-tab to keep.
  expect(stocksHash('stock', null, 'value')).toBe('#/stock');
});

it('opens links made before the sub-tabs on the overview', () => {
  expect(stocksHash('stock', '005930', 'overview')).toBe('#/stock/005930');
  for (const hash of ['#/stock/005930', '#/stock/005930/', '#/stock/005930/chart', '#/stock/005930/overview/x']) {
    expect(stocksViewOf(hash)).toEqual(view('stock', '005930'));
  }
});

it('reads the filings tab of the watchlist or one symbol, with the item read', () => {
  expect(filingsHash(null)).toBe('#/filings');
  expect(filingsHash('005930')).toBe('#/filings/005930');
  expect(stocksViewOf('#/filings')).toEqual(view('filings', null));
  expect(stocksViewOf('#/filings/')).toEqual(view('filings', null));
  expect(stocksViewOf(filingsHash('005930'))).toEqual(view('filings', '005930'));
  // An item key holds colons and slashes; it stays one segment.
  const item = 'filing:005930:dart/2026:1';
  expect(stocksViewOf(filingsHash('005930', item))).toEqual(view('filings', '005930', 'overview', item));
  expect(stocksViewOf(filingsHash(null, item))).toEqual(view('filings', null, 'overview', item));
  expect(filingsHash(null, 'x')).toBe('#/filings/all/x');
  // A malformed escape drops the item instead of throwing.
  expect(stocksViewOf('#/filings/005930/%E0%A4%A')).toEqual(view('filings', '005930'));
});

it('opens the dashboard\'s old stocks hashes on the same view', () => {
  expect(stocksViewOf('#/stocks')).toEqual(view('home', null));
  expect(stocksViewOf('#/stocks/')).toEqual(view('home', null));
  expect(stocksViewOf('#/stocks/schedule')).toEqual(view('schedule', null));
  expect(stocksViewOf('#/stocks/stock')).toEqual(view('stock', null));
  expect(stocksViewOf('#/stocks/stock/005930')).toEqual(view('stock', '005930'));
  expect(stocksViewOf('#/stocks/stock/005930/value')).toEqual(view('stock', '005930', 'value'));
  expect(stocksViewOf('#/stocks/stock/005930/news')).toEqual(view('stock', '005930'));
});

it('keeps a symbol with reserved characters in one hash segment', () => {
  const hash = stocksHash('stock', 'A/B C');
  expect(hash).toBe('#/stock/A%2FB%20C');
  expect(stocksViewOf(hash)).toEqual(view('stock', 'A/B C'));
  expect(stocksViewOf(stocksHash('stock', 'A/B C', 'flows'))).toEqual(view('stock', 'A/B C', 'flows'));
});

it('falls back to home for anything it does not know', () => {
  for (const hash of ['', '#', '#/unknown', '#/stockss', '#stock/005930', '#/schedules', '#/stocks/unknown']) {
    expect(stocksViewOf(hash)).toEqual(view('home', null));
  }
  // A malformed escape opens the stock tab without a symbol instead of throwing.
  expect(stocksViewOf('#/stock/%E0%A4%A')).toEqual(view('stock', null));
});

it('reads each screen of the trading record, the account by default', () => {
  for (const sub of TRADING_SUBS) {
    expect(stocksViewOf(tradingHash(sub))).toEqual(view('trading', null, 'overview', null, sub));
  }
  expect(stocksViewOf('#/trading')).toEqual(view('trading', null));
  expect(stocksViewOf('#/trading/unknown')).toEqual(view('trading', null));
  // The panel's address is not the trading tab.
  expect(stocksViewOf('#trading')).toEqual(view('home', null));
});
