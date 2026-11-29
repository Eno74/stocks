import { useSyncExternalStore } from 'react';
import type { Cached, CacheItem } from './cache.ts';
import type { Store } from './store.ts';

/** The current value of a store. Re-renders when this tab or another tab writes it. */
export function useStore<T>(store: Store<T>): T {
  return useSyncExternalStore(store.subscribe, store.get);
}

const EMPTY_CACHE: Cached<never> = { data: null, fetchedAt: null, error: null };
const readEmpty = () => EMPTY_CACHE;
const subscribeEmpty = () => () => {};

/** A null target stays subscribed to an empty cache without inventing a source key. */
export function useCached<T>(item: CacheItem<T> | null): Cached<T> {
  return useSyncExternalStore(item?.subscribe ?? subscribeEmpty, item?.get ?? readEmpty);
}
