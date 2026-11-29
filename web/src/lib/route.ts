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

/** One tab; `symbol` is the stock tab's symbol, null for its default. */
export type StocksView = { tab: StocksTab; symbol: string | null };

export const HOME_HASH = '#/';

/** '#/' is home, '#/schedule' a tab, '#/stock/005930' one symbol. Anything else falls back to home. */
export function stocksViewOf(hash: string): StocksView {
  const [tab, symbol] = hash.slice(HOME_HASH.length).split('/');
  if (!hash.startsWith(HOME_HASH) || (tab !== 'stock' && tab !== 'schedule')) return { tab: 'home', symbol: null };
  if (tab !== 'stock' || !symbol) return { tab, symbol: null };
  try {
    return { tab, symbol: decodeURIComponent(symbol) };
  } catch {
    return { tab, symbol: null };
  }
}

export function stocksHash(tab: StocksTab, symbol: string | null = null): string {
  if (tab === 'home') return HOME_HASH;
  if (tab === 'stock' && symbol) return `${HOME_HASH}stock/${encodeURIComponent(symbol)}`;
  return `${HOME_HASH}${tab}`;
}
