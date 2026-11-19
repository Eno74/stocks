import { useState } from 'react';
import { putStockWatchlist } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import { requestRefresh } from '../lib/refresh.ts';
import { useCached } from '../lib/useCached.ts';
import { errorMessage, type SaveState } from '../widgets/SaveStatus.tsx';

/**
 * Watchlist edits: every change is one PUT of the whole list; the screen shows the pending
 * list while saving and keeps it only once the server accepted it.
 */
export function useWatchlistEditor() {
  const watchlist = useCached(caches.stocksWatchlist);
  const [pending, setPending] = useState<string[] | null>(null);
  const [state, setState] = useState<SaveState>({ kind: 'idle' });

  async function commit(next: string[]) {
    setPending(next);
    setState({ kind: 'saving' });
    try {
      await putStockWatchlist(next);
    } catch (err) {
      setPending(null);
      setState({ kind: 'failed', message: errorMessage(err) });
      return;
    }
    const refreshed = await requestRefresh('stocksMarket');
    if (refreshed) setPending(null);
    setState({ kind: refreshed ? 'saved' : 'saved-not-refreshed' });
  }

  return {
    watchlist,
    /** False until the watchlist was fetched once or an edit is pending. */
    known: watchlist.data !== null || pending !== null,
    symbols: pending ?? watchlist.data ?? [],
    saving: state.kind === 'saving',
    state,
    commit,
  };
}
