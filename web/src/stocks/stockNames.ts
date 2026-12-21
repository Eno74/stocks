// The names of the symbols an order list shows (the auto-trading screens and the home's 자동매매 현황),
// read from GET /api/stocks/names once per symbol and page load and kept in memory only.
import { useEffect, useSyncExternalStore } from 'react';
import { stockLabel } from '../lib/format.ts';
import { getStockNames } from './api.ts';

/** The most symbols one request asks for (the server's limit). */
const BATCH = 100;

let names: ReadonlyMap<string, string> = new Map();
const asked = new Set<string>();
const listeners = new Set<() => void>();

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

/** Asks for the symbols not asked yet; a failed request lets a later list ask for its symbols again. */
function ask(symbols: readonly string[]): void {
  const fresh = symbols.filter((s) => !asked.has(s));
  for (let i = 0; i < fresh.length; i += BATCH) {
    const batch = fresh.slice(i, i + BATCH);
    for (const s of batch) asked.add(s);
    getStockNames(batch).then((got) => {
      const next = new Map(names);
      for (const [symbol, name] of Object.entries(got)) next.set(symbol, name);
      names = next;
      for (const listener of listeners) listener();
    }, () => {
      for (const s of batch) asked.delete(s);
    });
  }
}

/** The known names of symbols, asking for the unknown ones; a symbol without a name yet is absent. */
export function useStockNames(symbols: readonly string[]): ReadonlyMap<string, string> {
  const key = [...new Set(symbols)].sort().join(',');
  useEffect(() => {
    if (key !== '') ask(key.split(','));
  }, [key]);
  return useSyncExternalStore(subscribe, () => names);
}

/** "가람 미국대형주(0DTF01)" (stockLabel), or the symbol alone while its name is unknown. */
export function symbolText(symbol: string, known: ReadonlyMap<string, string>): string {
  return stockLabel(symbol, known.get(symbol));
}
