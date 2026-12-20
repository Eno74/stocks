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

export type StocksTab = 'home' | 'stock' | 'filings' | 'schedule' | 'review' | 'tax' | 'trading';

/** Sub-tabs of the stock tab; the overview is the symbol's own hash, so links made before the sub-tabs open it. */
export const STOCK_SUBS = ['overview', 'earnings', 'value', 'flows', 'filings'] as const;
export type StockSub = (typeof STOCK_SUBS)[number];

/** Screens of the auto-trading record (stocks/TradingScreen.tsx): the market strip links each. */
export const TRADING_SUBS = ['account', 'strategy', 'orders'] as const;
export type TradingSub = (typeof TRADING_SUBS)[number];

/**
 * One tab. `symbol` is the stock tab's symbol (null for its default) or the filings tab's one (null for the
 * whole watchlist). `sub` is the stock tab's sub-tab, `item` the entry the filings tab reads (null: none picked).
 */
export type StocksView = {
  tab: StocksTab;
  symbol: string | null;
  sub: StockSub;
  item: string | null;
  /** The trading tab's screen. */
  trading: TradingSub;
};

export const HOME_HASH = '#/';

/**
 * Opens home with the trading panel, where the owner resumes (ui/TradingPanel.tsx); the Discord /상태
 * reply links it (cmd/server tradingPanelPath). The panel takes it off the address once it opened.
 */
export const TRADING_HASH = '#trading';

/** The dashboard showed these views under '#/stocks…'; its links and old bookmarks open the same view here. */
const DASHBOARD_PREFIX = '#/stocks';

/** The filings tab's segment for the whole watchlist before an item; symbols are upper case, so it is never one. */
const WATCHLIST_SCOPE = 'all';

const isSub = (value: string | undefined): value is StockSub => (STOCK_SUBS as readonly string[]).includes(value ?? '');

const isTab = (value: string | undefined): value is Exclude<StocksTab, 'home'> =>
  value === 'stock' || value === 'filings' || value === 'schedule' || value === 'review' || value === 'tax' ||
  value === 'trading';

function decoded(segment: string | undefined): string | null {
  if (!segment) return null;
  try {
    return decodeURIComponent(segment);
  } catch {
    return null;
  }
}

/**
 * '#/' is home, '#/schedule', '#/tax' and '#/review' (the weekly reviews; the Discord review links it, cmd/server
 * weeklyReviewPath) tabs, '#/stock/005930' one symbol's overview and '#/stock/005930/value'
 * one of its other sub-tabs. '#/filings' reads the whole watchlist's filings, '#/filings/005930' one
 * symbol's, and a further segment the item read ('#/filings/all/<item>' within the whole watchlist).
 * '#/trading/strategy' is a screen of the trading record ('#/trading' and an unknown one: the account).
 * An unknown sub-tab opens the overview; anything else falls back to home. A dashboard hash
 * ('#/stocks', '#/stocks/stock/005930/value') reads as the same hash without its '/stocks'.
 */
export function stocksViewOf(hash: string): StocksView {
  if (hash === DASHBOARD_PREFIX || hash.startsWith(`${DASHBOARD_PREFIX}/`)) {
    hash = HOME_HASH + hash.slice(DASHBOARD_PREFIX.length + 1);
  }
  const [tab, symbol, third] = hash.slice(HOME_HASH.length).split('/');
  const none = { symbol: null, sub: 'overview', item: null, trading: 'account' } as const;
  if (!hash.startsWith(HOME_HASH) || !isTab(tab)) return { ...none, tab: 'home' };
  if (tab === 'filings') {
    return { ...none, tab, symbol: symbol === WATCHLIST_SCOPE ? null : decoded(symbol), item: decoded(third) };
  }
  if (tab === 'schedule' || tab === 'review' || tab === 'tax') return { ...none, tab };
  // The second segment of the trading tab is its screen.
  if (tab === 'trading') return { ...none, tab, trading: TRADING_SUBS.find((s) => s === symbol) ?? 'account' };
  const shown = decoded(symbol);
  return { ...none, tab, symbol: shown, sub: shown !== null && isSub(third) ? third : 'overview' };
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

/** The hash of a screen of the trading record. */
export function tradingHash(sub: TradingSub): string {
  return `${HOME_HASH}trading/${sub}`;
}

/** The filings tab of one symbol, or of the whole watchlist (null), reading item when one is given. */
export function filingsHash(symbol: string | null, item: string | null = null): string {
  const scope = symbol === null ? '' : `/${encodeURIComponent(symbol)}`;
  if (item === null) return `${HOME_HASH}filings${scope}`;
  return `${HOME_HASH}filings${scope || `/${WATCHLIST_SCOPE}`}/${encodeURIComponent(item)}`;
}
