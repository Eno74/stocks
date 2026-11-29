// Watchlist period returns table (#96): column labels, sort order and cell text.
import type { StockReturnPeriod, StockReturns } from './model.ts';
import { formatRate } from './stocks.ts';

export const RETURN_PERIOD_LABELS: Readonly<Record<StockReturnPeriod, string>> = {
  '1d': '1일',
  '1w': '1주',
  '1m': '1개월',
  '3m': '3개월',
  '6m': '6개월',
  '1y': '1년',
  ytd: '연초 이후',
};

/** Table order: the watchlist's own (`period` null), or one period's return, highest first when `descending`. */
export interface ReturnSort {
  period: StockReturnPeriod | null;
  descending: boolean;
}

export const WATCHLIST_ORDER: ReturnSort = { period: null, descending: true };

/** The order after clicking a period's header: highest first, then lowest first, then the watchlist's again. */
export function nextReturnSort(current: ReturnSort, period: StockReturnPeriod): ReturnSort {
  if (current.period !== period) return { period, descending: true };
  return current.descending ? { period, descending: false } : WATCHLIST_ORDER;
}

/** Rows in sort order; rows without that period's return go last either way, ties keep the watchlist order. */
export function sortReturns(rows: readonly StockReturns[], sort: ReturnSort): StockReturns[] {
  const { period } = sort;
  if (period === null) return [...rows];
  const sign = sort.descending ? -1 : 1;
  return [...rows].sort((a, b) => {
    const x = a.returns[period]?.change ?? null;
    const y = b.returns[period]?.change ?? null;
    if (x === null || y === null) return x === y ? 0 : x === null ? 1 : -1;
    return sign * (x - y);
  });
}

/** "+1.23%" for a ratio of 0.0123; "—" without a return. */
export function returnText(change: number | null): string {
  return change === null ? '—' : formatRate(change * 100);
}
