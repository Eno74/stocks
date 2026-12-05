import { useEffect, useState } from 'react';
import { getStockReturns, STOCK_RETURN_PERIODS } from './api.ts';
import { caches } from '../lib/cache.ts';
import type { StockReturns } from './model.ts';
import { nextReturnSort, RETURN_PERIOD_LABELS, type ReturnSort, returnText, sortReturns, WATCHLIST_ORDER } from './returns.ts';
import { marketOf, toneOf } from './stocks.ts';
import { useCached } from '../lib/useCached.ts';
import { Card, CardState } from '../ui/Card.tsx';

export type ReturnsState = { key: string; rows: StockReturns[] } | { key: string; error: string };

/**
 * The watchlist's period returns; refetched when the watchlist changes. The home fetches them once
 * for both the period-returns card and the heatmap.
 */
export function useStockReturns(): ReturnsState | null {
  const key = useCached(caches.stocksWatchlist).data?.join(',') ?? '';
  const [state, setState] = useState<ReturnsState | null>(null);
  useEffect(() => {
    let current = true;
    getStockReturns().then(
      (rows) => { if (current) setState({ key, rows }); },
      (err: unknown) => {
        if (current) setState({ key, error: err instanceof Error ? err.message : '기간 수익률을 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [key]);
  return state?.key === key ? state : null;
}

/** 관심 종목 기간 수익률 card of the stocks home: one row per watchlist symbol, sortable by period; a row opens the stock tab. */
export function ReturnsCard({ state, selected, onOpen }: { state: ReturnsState | null; selected: string | null; onOpen(symbol: string): void }) {
  return (
    <Card
      title="관심 종목 기간 수익률"
      meta={<span className="stocks-sub">저장된 일봉 종가 · 종목마다 자기 통화 · 매일 장 마감 후 갱신</span>}
      summary="1주·1개월·1년"
    >
      {state === null ? (
        <CardState kind="loading">기간 수익률을 계산하는 중입니다…</CardState>
      ) : 'error' in state ? (
        <CardState kind="error">{state.error}</CardState>
      ) : state.rows.length === 0 ? (
        <CardState kind="empty">관심 종목이 없습니다. 편집에서 종목을 추가하세요.</CardState>
      ) : (
        <ReturnsTable rows={state.rows} selected={selected} onOpen={onOpen} />
      )}
    </Card>
  );
}

function ReturnsTable({ rows, selected, onOpen }: {
  rows: readonly StockReturns[];
  selected: string | null;
  onOpen(symbol: string): void;
}) {
  const [sort, setSort] = useState<ReturnSort>(WATCHLIST_ORDER);
  const quotes = useCached(caches.stocksQuotes).data;
  const names = new Map((quotes ?? []).map((q) => [q.symbol, q.name] as const));
  const direction = sort.descending ? 'descending' : 'ascending';

  return (
    <div className="stocks-returns">
      <div className="stocks-table-wrap">
        <table className="stocks-table stocks-returns-table">
          <thead>
            <tr>
              <th scope="col" aria-sort={sort.period === null ? 'other' : undefined}>
                <button type="button" className="stocks-sort" onClick={() => setSort(WATCHLIST_ORDER)} title="관심 종목 순서로">
                  종목
                </button>
              </th>
              {STOCK_RETURN_PERIODS.map((id) => (
                <th key={id} scope="col" aria-sort={sort.period === id ? direction : undefined}>
                  <button type="button" className="stocks-sort" onClick={() => setSort((s) => nextReturnSort(s, id))}>
                    {RETURN_PERIOD_LABELS[id]}
                    <span className="stocks-sort-mark" aria-hidden="true">
                      {sort.period === id ? (sort.descending ? ' ▼' : ' ▲') : ''}
                    </span>
                  </button>
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {sortReturns(rows, sort).map((row) => (
              // The name button is the keyboard path; its click bubbles to the row.
              <tr key={row.symbol} className={row.symbol === selected ? 'is-selected' : undefined} onClick={() => onOpen(row.symbol)}>
                <td>
                  <button type="button" className="stocks-row-pick" aria-pressed={row.symbol === selected}>
                    <span className="stocks-name">{names.get(row.symbol) ?? row.symbol}</span>
                    <span className="stocks-sub">
                      {row.symbol} · {marketOf(row.symbol)} · {row.date === null ? '일봉 없음' : `${row.date} 종가`}
                    </span>
                  </button>
                </td>
                {STOCK_RETURN_PERIODS.map((id) => {
                  const r = row.returns[id];
                  return r === null ? (
                    <td key={id} className="stocks-sub" title="그 기간의 일봉이 없습니다">—</td>
                  ) : (
                    <td key={id} className={`stock-${toneOf(r.change)}`} title={`${r.from} 종가 대비`}>{returnText(r.change)}</td>
                  );
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <p className="stocks-sub">
        수정 종가로 잰 가격 수익률입니다. 기준은 그 기간 전 같은 날짜, 그날 장이 쉬었으면 그 직전 거래일의 종가이고, 연초 이후는
        지난해 마지막 거래일 종가입니다. 일봉이 그 날짜까지 없으면 —로 둡니다. 칸에 올리면 기준일이 보입니다.
      </p>
    </div>
  );
}
