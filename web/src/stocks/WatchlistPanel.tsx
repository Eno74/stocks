import { type PointerEvent, useRef, useState } from 'react';
import { putStockWatchlist } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import { moveItem } from '../lib/links.ts';
import type { StockSearchResult } from '../lib/model.ts';
import { requestRefresh } from '../lib/refresh.ts';
import { currencyOf, formatPrice, marketOf } from '../lib/stocks.ts';
import { useCached } from '../lib/useCached.ts';
import { usePointerDrag } from '../lib/usePointerDrag.ts';
import { CacheStatus } from '../widgets/CacheStatus.tsx';
import { errorMessage, SaveMessage, type SaveState, Toast } from '../widgets/SaveStatus.tsx';
import { StockChange } from '../widgets/StockChange.tsx';
import { StockSearch } from './StockSearch.tsx';

/**
 * Watchlist tab: search to add, drag a row to reorder, delete per row. Every
 * change is one PUT of the whole list; the screen keeps it only once the server accepted it.
 */
export function WatchlistPanel({ selected, onSelect }: { selected: string | null; onSelect(symbol: string): void }) {
  const watchlist = useCached(caches.stocksWatchlist);
  const quotes = useCached(caches.stocksQuotes);
  const [pending, setPending] = useState<string[] | null>(null);
  const [state, setState] = useState<SaveState>({ kind: 'idle' });
  const listRef = useRef<HTMLUListElement>(null);

  const symbols = pending ?? watchlist.data ?? [];
  const saving = state.kind === 'saving';
  const quoteOf = new Map((quotes.data ?? []).map((q) => [q.symbol, q] as const));
  // Names of symbols added in this session, before their quote arrives.
  const [names, setNames] = useState<ReadonlyMap<string, string>>(new Map());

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

  function add(result: StockSearchResult) {
    if (saving || symbols.includes(result.symbol)) return;
    setNames((current) => new Map(current).set(result.symbol, result.name));
    void commit([...symbols, result.symbol]);
  }

  /** Index of the row whose center is nearest to the pointer. */
  function nearest(x: number, y: number): number {
    const items = Array.from(listRef.current?.children ?? []);
    let best = 0;
    let bestDistance = Number.POSITIVE_INFINITY;
    items.forEach((item, index) => {
      const rect = item.getBoundingClientRect();
      const distance = Math.hypot(rect.left + rect.width / 2 - x, rect.top + rect.height / 2 - y);
      if (distance < bestDistance) {
        bestDistance = distance;
        best = index;
      }
    });
    return best;
  }

  const pointer = usePointerDrag<{ from: number; over: number }>({
    threshold: 6,
    axis: 'distance',
    capture: 'threshold',
    onMove: (press, event) => press.moved
      ? { ...press.data, over: nearest(event.clientX, event.clientY) }
      : press.data,
    onEnd: (press) => {
      if (press.moved && press.data.over !== press.data.from) {
        void commit(moveItem(symbols, press.data.from, press.data.over));
      }
    },
  });
  const drag = pointer.drag;

  function onPointerDown(event: PointerEvent<HTMLLIElement>, index: number) {
    if (saving) return;
    pointer.start(event, () => ({ from: index, over: index }));
  }

  return (
    <div className="stocks-watchlist">
      <StockSearch onPick={add} picked={new Set(symbols)} />
      {watchlist.data === null && pending === null ? (
        <p className="stocks-note">아직 자료를 가져오지 않았습니다.</p>
      ) : symbols.length === 0 ? (
        <p className="stocks-note">관심 종목이 없습니다. 위 검색창에서 종목을 찾아 추가하세요.</p>
      ) : (
        <ul ref={listRef} className="stocks-rows" aria-label="관심 종목">
          {symbols.map((symbol, index) => {
            const quote = quoteOf.get(symbol);
            const name = quote?.name ?? names.get(symbol) ?? symbol;
            const classes = ['stocks-row'];
            if (symbol === selected) classes.push('is-selected');
            if (drag?.moved && index === drag.data.from) classes.push('is-dragging');
            if (drag?.moved && index === drag.data.over && index !== drag.data.from) {
              classes.push(drag.data.over < drag.data.from ? 'drop-before' : 'drop-after');
            }
            return (
              <li key={symbol} className={classes.join(' ')} onPointerDown={(event) => onPointerDown(event, index)}>
                <button
                  type="button"
                  className="stocks-row-pick"
                  aria-pressed={symbol === selected}
                  title="눌러서 보기, 끌어서 순서 변경"
                  onClick={(event) => {
                    if (!pointer.consumeClick(event)) onSelect(symbol);
                  }}
                >
                  <span className="stocks-name">{name}</span>
                  <span className="stocks-sub">{symbol} · {quote?.market ?? marketOf(symbol)}</span>
                </button>
                <span className="stocks-price">
                  {quote === undefined ? '시세 없음' : formatPrice(quote.price, quote.currency)}
                </span>
                <StockChange
                  change={quote?.change ?? null}
                  rate={quote?.changeRate ?? null}
                  currency={quote?.currency ?? currencyOf(symbol)}
                />
                <button
                  type="button"
                  className="pill pill-danger"
                  aria-label={`${name} 삭제`}
                  disabled={saving}
                  onClick={(event) => {
                    if (!pointer.consumeClick(event)) void commit(symbols.filter((s) => s !== symbol));
                  }}
                >
                  삭제
                </button>
              </li>
            );
          })}
        </ul>
      )}
      <CacheStatus cached={watchlist} label="관심 종목" />
      <CacheStatus cached={quotes} label="주식 시세" />
      {saving && <Toast>관심 종목을 서버에 저장하는 중입니다…</Toast>}
      <SaveMessage state={state} />
    </div>
  );
}
