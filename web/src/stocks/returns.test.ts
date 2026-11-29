import { describe, expect, it } from 'vitest';
import type { StockReturnPeriod, StockReturns } from './model.ts';
import { nextReturnSort, returnText, sortReturns, WATCHLIST_ORDER } from './returns.ts';

function row(symbol: string, changes: Partial<Record<StockReturnPeriod, number>>): StockReturns {
  const at = (id: StockReturnPeriod) => (changes[id] === undefined ? null : { from: '2026-11-26', change: changes[id] });
  return {
    symbol,
    date: '2026-11-27',
    close: 100,
    returns: { '1d': at('1d'), '1w': at('1w'), '1m': at('1m'), '3m': at('3m'), '6m': at('6m'), '1y': at('1y'), ytd: at('ytd') },
  };
}

const symbols = (rows: readonly StockReturns[]) => rows.map((r) => r.symbol);

describe('sortReturns', () => {
  const rows = [
    row('A', { '1d': 0.01, '1y': 0.5 }),
    row('B', { '1d': -0.02 }),
    row('C', { '1d': 0.03, '1y': -0.1 }),
    row('D', { '1d': 0.01, '1y': 0.2 }),
  ];

  it('keeps the watchlist order by default', () => {
    expect(symbols(sortReturns(rows, WATCHLIST_ORDER))).toEqual(['A', 'B', 'C', 'D']);
  });

  it('orders by one period, ties in watchlist order', () => {
    expect(symbols(sortReturns(rows, { period: '1d', descending: true }))).toEqual(['C', 'A', 'D', 'B']);
    expect(symbols(sortReturns(rows, { period: '1d', descending: false }))).toEqual(['B', 'A', 'D', 'C']);
  });

  it('puts rows without the return last in both directions', () => {
    expect(symbols(sortReturns(rows, { period: '1y', descending: true }))).toEqual(['A', 'D', 'C', 'B']);
    expect(symbols(sortReturns(rows, { period: '1y', descending: false }))).toEqual(['C', 'D', 'A', 'B']);
  });
});

describe('nextReturnSort', () => {
  it('cycles highest first, lowest first, then the watchlist order', () => {
    const first = nextReturnSort(WATCHLIST_ORDER, '3m');
    expect(first).toEqual({ period: '3m', descending: true });
    const second = nextReturnSort(first, '3m');
    expect(second).toEqual({ period: '3m', descending: false });
    expect(nextReturnSort(second, '3m')).toEqual(WATCHLIST_ORDER);
    expect(nextReturnSort(second, '1d')).toEqual({ period: '1d', descending: true });
  });
});

describe('returnText', () => {
  it('shows a percent with its sign and a dash without a return', () => {
    expect(returnText(0.0123)).toBe('+1.23%');
    expect(returnText(-0.5)).toBe('-50.00%');
    expect(returnText(0)).toBe('0.00%');
    expect(returnText(null)).toBe('—');
  });
});
