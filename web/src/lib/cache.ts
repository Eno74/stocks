import { isMarketCalendar, isMarketIndexList, isMarketWeather, isStockEventList, isStockGradeList, isWatchlistFigures } from '../stocks/api.ts';
import type {
  MarketCalendar,
  MarketIndex,
  MarketWeather,
  StockEventList,
  StockGradeList,
  StockQuote,
  WatchlistFigures,
} from '../stocks/model.ts';
import { isRecord } from './guards.ts';
import { defineStore, removeStoredValues, type Store } from './store.ts';

export interface CacheError {
  message: string;
  /** Epoch milliseconds. */
  at: number;
}

/**
 * Cached copy of one data source. A failed refresh keeps the last good data,
 * so a card can still show it with its age next to the error.
 */
export interface Cached<T> {
  data: T | null;
  /** Epoch milliseconds of the refresh that produced data. */
  fetchedAt: number | null;
  error: CacheError | null;
}

export type CacheItem<T> = Store<Cached<T>>;

const EMPTY: Cached<never> = { data: null, fetchedAt: null, error: null };
const CACHE_PREFIX = 'stocks:cache:';

/** `isData` rejects stored data of an outdated shape; the cache then starts uncollected. */
function parseCached<T>(raw: unknown, isData?: (data: unknown) => data is T): Cached<T> | undefined {
  if (!isRecord(raw) || !('data' in raw)) return undefined;
  const { data, fetchedAt, error } = raw;
  if (fetchedAt !== null && typeof fetchedAt !== 'number') return undefined;
  if (error !== null && !(isRecord(error) && typeof error.message === 'string' && typeof error.at === 'number')) {
    return undefined;
  }
  if (data !== null && isData !== undefined && !isData(data)) return undefined;
  return raw as unknown as Cached<T>;
}

function defineCache<T>(name: string, isData?: (data: unknown) => data is T): CacheItem<T> {
  return defineStore<Cached<T>>(`${CACHE_PREFIX}${name}`, EMPTY, (raw) => parseCached(raw, isData));
}

export const caches = {
  stocksWatchlist: defineCache<string[]>('stocksWatchlist'),
  stocksQuotes: defineCache<StockQuote[]>('stocksQuotes'),
  stocksIndices: defineCache<MarketIndex[]>('stocksIndices', isMarketIndexList),
  /** Earnings, dividend and lock-up dates of the watchlist; malformed stored shapes are dropped. */
  stocksEvents: defineCache<StockEventList>('stocksEvents', isStockEventList),
  /** FRED market weather signals; malformed stored shapes are dropped. */
  stocksWeather: defineCache<MarketWeather>('stocksWeather', isMarketWeather),
  /** Newest grade of each tracked symbol; malformed stored shapes are dropped. */
  stocksGrades: defineCache<StockGradeList>('stocksGrades', isStockGradeList),
  /** Market cap and last month of closes of each watchlist symbol; malformed stored shapes are dropped. */
  stocksFigures: defineCache<WatchlistFigures>('stocksFigures', isWatchlistFigures),
  /** KRX and NYSE closed days and special hours as the server's order sessions have them (marketSchedule.ts). */
  stocksCalendar: defineCache<MarketCalendar>('stocksCalendar', isMarketCalendar),
};

let generation = 0;

/** Every cache holds what one account was served, so signing out or switching accounts drops them all. */
export function clearAccountCaches(): void {
  generation += 1;
  removeStoredValues((key) => key.startsWith(CACHE_PREFIX));
}

// ---- refreshing ----

/** Shown when a refreshed value could not be written to localStorage. */
export const STORAGE_ERROR = '브라우저 저장소에 자료를 저장하지 못했습니다. 이 탭에서만 유지됩니다.';

// Refreshes of one key run one at a time in call order, so a slow, older
// response can never overwrite newer data. The next fetch starts only after
// the previous one finished, which also means a refresh requested after a save
// always reads what the save wrote.
const queues = new Map<string, Promise<unknown>>();

/**
 * Stores the result of fetchData in item and resolves true when the item then
 * holds no error. When fetchData rejects, the previous data and fetchedAt stay
 * and only the error is recorded, and the returned promise still resolves, so
 * one broken source cannot stop the others from refreshing. Calls for the same
 * item run one after another; a refresh started for an account that has since
 * signed out stores nothing.
 */
export function refreshCache<T>(item: CacheItem<T>, fetchData: () => Promise<T | null>): Promise<boolean> {
  const startedGeneration = generation;
  const run = (queues.get(item.key) ?? Promise.resolve()).then(() => store(item, fetchData, startedGeneration));
  queues.set(item.key, run);
  return run;
}

async function store<T>(item: CacheItem<T>, fetchData: () => Promise<T | null>, startedGeneration: number): Promise<boolean> {
  const stale = () => startedGeneration !== generation;
  if (stale()) return false;
  let data: T | null;
  try {
    data = await fetchData();
  } catch (err) {
    if (stale()) return false;
    const message = err instanceof Error ? err.message : String(err);
    item.set({ ...item.get(), error: { message, at: Date.now() } });
    return false;
  }
  if (stale()) return false;
  const fresh: Cached<T> = { data, fetchedAt: Date.now(), error: null };
  if (item.set(fresh)) return true;
  item.set({ ...fresh, error: { message: STORAGE_ERROR, at: Date.now() } });
  return false;
}
