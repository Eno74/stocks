import { useSyncExternalStore } from 'react';

// One HTML page; the hash picks the tab, so the server needs no route table and
// the browser's back button walks back through the tabs.

function subscribe(listener: () => void): () => void {
  addEventListener('hashchange', listener);
  return () => removeEventListener('hashchange', listener);
}

/** The current hash; re-renders on every change. */
export function useShownHash(): string {
  return useSyncExternalStore(subscribe, () => location.hash);
}

/** Pushes a history entry, except for the hash already shown (no duplicate back step). */
export function pushHash(hash: string): void {
  if (location.hash !== hash) location.hash = hash;
}

export type StocksTab = 'home' | 'stock' | 'schedule';

/** Sub-tabs of the stock tab; the overview is the symbol's own hash, so links made before the sub-tabs open it. */
export const STOCK_SUBS = ['overview', 'earnings', 'value', 'flows', 'filings'] as const;
export type StockSub = (typeof STOCK_SUBS)[number];

/** One tab; `symbol` is the stock tab's symbol, null for its default. `sub` is the stock tab's sub-tab. */
export type StocksView = { tab: StocksTab; symbol: string | null; sub: StockSub };

export const HOME_HASH = '#/';

const isSub = (value: string | undefined): value is StockSub => (STOCK_SUBS as readonly string[]).includes(value ?? '');

/**
 * '#/' is home, '#/schedule' a tab, '#/stock/005930' one symbol's overview and '#/stock/005930/value'
 * one of its other sub-tabs. An unknown sub-tab opens the overview; anything else falls back to home.
 */
export function stocksViewOf(hash: string): StocksView {
  const [tab, symbol, sub] = hash.slice(HOME_HASH.length).split('/');
  if (!hash.startsWith(HOME_HASH) || (tab !== 'stock' && tab !== 'schedule')) return { tab: 'home', symbol: null, sub: 'overview' };
  if (tab !== 'stock' || !symbol) return { tab, symbol: null, sub: 'overview' };
  const shownSub = isSub(sub) ? sub : 'overview';
  try {
    return { tab, symbol: decodeURIComponent(symbol), sub: shownSub };
  } catch {
    return { tab, symbol: null, sub: 'overview' };
  }
}

/** Items of the top menu. 공시·리포트 opens the stock tab's filings sub-tab, so it is the stock tab's own item there. */
export type StocksMenu = 'home' | 'stock' | 'filings' | 'schedule';

/** The menu item a view belongs to. */
export function stocksMenuOf(view: StocksView): StocksMenu {
  return view.tab === 'stock' && view.sub === 'filings' ? 'filings' : view.tab;
}

/** The hash of a tab; a sub-tab needs a symbol, and the overview keeps the symbol's plain hash. */
export function stocksHash(tab: StocksTab, symbol: string | null = null, sub: StockSub = 'overview'): string {
  if (tab === 'home') return HOME_HASH;
  if (tab === 'stock' && symbol) {
    const base = `${HOME_HASH}stock/${encodeURIComponent(symbol)}`;
    return sub === 'overview' ? base : `${base}/${sub}`;
  }
  return `${HOME_HASH}${tab}`;
}
