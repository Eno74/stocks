// Wires the page to its data. There is no background process on the web: the
// open page itself refreshes the caches, on start and then on a timer while it
// is visible. Each refresh runs on its own and records its own failure.
import { caches, refreshCache } from './lib/cache.ts';
import { removeStoredValues } from './lib/store.ts';
import { isRefreshTargetActive, type RefreshTarget, type Refresher, registerRefreshers, requestRefresh } from './lib/refresh.ts';
import {
  activeAccount,
  canRefresh,
  checkSession,
  consumeLoginResult,
  getSession,
  subscribeSession,
  watchSession,
} from './lib/session.ts';
import {
  getMarketCalendar,
  getMarketIndices,
  getMarketWeather,
  getStockEvents,
  getStockGrades,
  getStockQuotes,
  getStockWatchlist,
  getWatchlistFigures,
} from './stocks/api.ts';

/** Events, weather, grades, watchlist figures and ECOS figures change a few times a day at most. */
const SLOW_PERIOD_MS = 15 * 60_000;
// The timer checks once a minute, so this leaves 5 seconds of slack.
const MARKET_PERIOD_MS = 55_000;
/** How often the timer checks whether a refresh is due. */
const CHECK_MS = 60_000;

/** Watchlist, then its quotes, together with the indices. An unknown watchlist leaves the quotes alone. */
async function refreshStocksMarket(): Promise<boolean> {
  const [quotes, indices] = await Promise.all([
    refreshCache(caches.stocksWatchlist, getStockWatchlist).then((watchlistOk) => {
      const symbols = caches.stocksWatchlist.get().data;
      if (symbols === null) return false;
      return refreshCache(caches.stocksQuotes, async () => symbols.length === 0 ? [] : getStockQuotes(symbols))
        .then((ok) => ok && watchlistOk);
    }),
    refreshCache(caches.stocksIndices, getMarketIndices),
  ]);
  return quotes && indices;
}

const SLOW_TARGETS: readonly RefreshTarget[] = ['stocksEvents', 'stocksWeather', 'stocksGrades', 'stocksFigures'];
/** The market calendar drives session times on every screen, so it refreshes whatever is on screen. */
const CALENDAR_TARGET: RefreshTarget = 'stocksCalendar';

/** Registers the refreshers and starts the periodic refresh. Returns a function that stops everything. */
export function startApp(): () => void {
  // Card layouts saved while cards could be moved, hidden and folded, and the cache of the ECOS card that
  // is gone: nothing reads them any more.
  removeStoredValues((key) => key.startsWith('stocks:cards:') || key === 'stocks:cache:economy');
  consumeLoginResult();
  const unwatchSession = watchSession();
  // Nothing is fetched for a browser that is not signed in.
  const guarded = (refresh: Refresher): Refresher => () => (canRefresh() ? refresh() : Promise.resolve(false));
  registerRefreshers({
    stocksMarket: guarded(refreshStocksMarket),
    stocksEvents: guarded(() => refreshCache(caches.stocksEvents, getStockEvents)),
    stocksWeather: guarded(() => refreshCache(caches.stocksWeather, getMarketWeather)),
    stocksGrades: guarded(() => refreshCache(caches.stocksGrades, getStockGrades)),
    stocksFigures: guarded(() => refreshCache(caches.stocksFigures, getWatchlistFigures)),
    stocksCalendar: guarded(() => refreshCache(caches.stocksCalendar, getMarketCalendar)),
  });

  const refreshActive = (targets: readonly RefreshTarget[]) => {
    for (const target of targets) if (isRefreshTargetActive(target)) void requestRefresh(target);
  };

  let slowAt = 0;
  let marketAt = 0;
  let checkedAt = Date.now();
  let refreshedFor: string | null = null;
  // A sign-in (or a different account) fetches everything on screen at once.
  const unsubscribeSession = subscribeSession(() => {
    const account = activeAccount();
    const key = canRefresh() && account !== null ? `${getSession().kind}:${account.id}` : null;
    if (key !== null && key !== refreshedFor) {
      refreshedFor = key;
      slowAt = Date.now();
      marketAt = slowAt;
      refreshActive(['stocksMarket', ...SLOW_TARGETS]);
      void requestRefresh(CALENDAR_TARGET);
    } else if (key === null) {
      refreshedFor = null;
    }
  });
  void checkSession();

  const refreshDue = () => {
    if (document.hidden) return;
    const now = Date.now();
    if (getSession().kind === 'offline' && now - checkedAt >= CHECK_MS) {
      checkedAt = now;
      void checkSession();
    }
    if (!canRefresh()) return;
    if (now - marketAt >= MARKET_PERIOD_MS) {
      marketAt = now;
      refreshActive(['stocksMarket']);
    }
    if (now - slowAt >= SLOW_PERIOD_MS) {
      slowAt = now;
      refreshActive(SLOW_TARGETS);
      void requestRefresh(CALENDAR_TARGET);
    }
  };

  const timer = window.setInterval(refreshDue, CHECK_MS);
  document.addEventListener('visibilitychange', refreshDue);

  return () => {
    window.clearInterval(timer);
    document.removeEventListener('visibilitychange', refreshDue);
    unsubscribeSession();
    unwatchSession();
  };
}
