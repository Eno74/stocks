import { useEffect, useRef, useState } from 'react';
import { searchStocks } from './api.ts';
import type { StockSearchResult } from './model.ts';

const DEBOUNCE_MS = 300;

type SearchState =
  | { kind: 'idle' }
  | { kind: 'loading' }
  | { kind: 'done'; results: StockSearchResult[] }
  | { kind: 'failed'; message: string };

/**
 * Symbol search box. Only the latest request's answer is shown; slower earlier ones are dropped.
 * `action` labels each result's button; `clearOnPick` empties the box after a pick or an open.
 * With `onOpen` a result's name opens the symbol too; `hint` is the key that focuses the box.
 */
export function StockSearch({ onPick, onOpen, picked, action = '추가', clearOnPick = false, placeholder = '종목명 또는 코드·티커', hint }: {
  onPick(result: StockSearchResult): void;
  onOpen?(result: StockSearchResult): void;
  picked?: ReadonlySet<string>;
  action?: string;
  clearOnPick?: boolean;
  placeholder?: string;
  hint?: string;
}) {
  const [query, setQuery] = useState('');
  const [state, setState] = useState<SearchState>({ kind: 'idle' });
  const requestNo = useRef(0);

  useEffect(() => {
    const q = query.trim();
    const no = ++requestNo.current;
    if (q === '') {
      setState({ kind: 'idle' });
      return;
    }
    const timer = window.setTimeout(() => {
      setState({ kind: 'loading' });
      searchStocks(q).then(
        (results) => { if (no === requestNo.current) setState({ kind: 'done', results }); },
        (err: unknown) => {
          if (no !== requestNo.current) return;
          setState({ kind: 'failed', message: err instanceof Error ? err.message : '검색하지 못했습니다.' });
        },
      );
    }, DEBOUNCE_MS);
    return () => window.clearTimeout(timer);
  }, [query]);

  return (
    <div className="stocks-search">
      <input
        type="search"
        placeholder={placeholder}
        aria-label="종목 검색"
        value={query}
        onChange={(event) => setQuery(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === 'Escape') setQuery('');
        }}
      />
      {hint !== undefined && query === '' && <span className="stocks-search-key" aria-hidden="true">{hint}</span>}
      {state.kind !== 'idle' && (
        <div className="stocks-search-out">
          {state.kind === 'loading' && <p className="card-note" role="status">찾는 중입니다…</p>}
          {state.kind === 'failed' && <p className="cache-error" role="alert">{state.message}</p>}
          {state.kind === 'done' && state.results.length === 0 && <p className="card-note">찾은 종목이 없습니다.</p>}
          {state.kind === 'done' && state.results.length > 0 && (
            <ul className="stocks-search-results" aria-label="검색 결과">
              {state.results.map((result) => {
                const added = picked?.has(result.symbol) ?? false;
                return (
                  <li key={result.symbol}>
                    {onOpen === undefined ? (
                      <span className="stocks-name">{result.name}</span>
                    ) : (
                      <button
                        type="button"
                        className="stocks-row-pick"
                        aria-label={`${result.name} 보기`}
                        onClick={() => {
                          onOpen(result);
                          if (clearOnPick) setQuery('');
                        }}
                      >
                        <span className="stocks-name">{result.name}</span>
                      </button>
                    )}
                    <span className="stocks-sub">{result.symbol} · {result.market}</span>
                    <button
                      type="button"
                      className="pill pill-quiet"
                      disabled={added}
                      aria-label={added ? `${result.name} ${action}됨` : `${result.name} ${action}`}
                      onClick={() => {
                        onPick(result);
                        if (clearOnPick) setQuery('');
                      }}
                    >
                      {added ? `${action}됨` : action}
                    </button>
                  </li>
                );
              })}
            </ul>
          )}
        </div>
      )}
    </div>
  );
}
