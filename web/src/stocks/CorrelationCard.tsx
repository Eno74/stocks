import { useEffect, useState } from 'react';
import { CORRELATION_WINDOWS, getStockCorrelation } from './api.ts';
import { caches } from '../lib/cache.ts';
import type { CorrelationWindow, StockCorrelation } from './model.ts';
import {
  CORRELATION_WINDOW_LABELS,
  type CorrelationPair,
  correlationPairs,
  correlationShade,
  correlationText,
  effectiveText,
  extremePairs,
  shareText,
} from './correlation.ts';
import { useCached } from '../lib/useCached.ts';
import { Card, CardState } from '../ui/Card.tsx';

type State = { key: string; data: StockCorrelation } | { key: string; error: string };

/** The watchlist's correlation over span; refetched when the watchlist or the span changes. */
function useStockCorrelation(span: CorrelationWindow): State | null {
  const key = `${span}:${useCached(caches.stocksWatchlist).data?.join(',') ?? ''}`;
  const [state, setState] = useState<State | null>(null);
  useEffect(() => {
    let current = true;
    getStockCorrelation(span).then(
      (data) => { if (current) setState({ key, data }); },
      (err: unknown) => {
        if (current) setState({ key, error: err instanceof Error ? err.message : '상관관계를 계산하지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [key, span]);
  return state?.key === key ? state : null;
}

/**
 * 관심 종목 상관·실효 분산 card of the stocks home: the daily-return correlation matrix of the
 * watchlist over a chosen window and how many independent bets it amounts to at equal weights.
 */
export function CorrelationCard({ selected, onOpen }: { selected: string | null; onOpen(symbol: string): void }) {
  const [span, setSpan] = useState<CorrelationWindow>('6m');
  const state = useStockCorrelation(span);
  return (
    <Card
      title="관심 종목 상관·실효 분산"
      meta={<span className="stocks-sub">저장된 일봉 · 일간 수익률 · 같은 비중 가정 · 매일 장 마감 후 갱신</span>}
      summary={state === null || 'error' in state || state.data.effectiveBets === null
        ? undefined
        : `실효 ${effectiveText(state.data.effectiveBets)}`}
      toolbar={
        /* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */
        <div className="stocks-segment" role="group" aria-label="기간">
          {CORRELATION_WINDOWS.map((id) => (
            <button key={id} type="button" aria-pressed={span === id} onClick={() => setSpan(id)}>
              {CORRELATION_WINDOW_LABELS[id]}
            </button>
          ))}
        </div>
      }
    >
      {state === null ? (
        <CardState kind="loading">상관관계를 계산하는 중입니다…</CardState>
      ) : 'error' in state ? (
        <CardState kind="error">{state.error}</CardState>
      ) : state.data.symbols.length === 0 ? (
        <CardState kind="empty">관심 종목이 없습니다. 편집에서 종목을 추가하세요.</CardState>
      ) : (
        <CorrelationBody data={state.data} selected={selected} onOpen={onOpen} />
      )}
    </Card>
  );
}

function CorrelationBody({ data, selected, onOpen }: { data: StockCorrelation; selected: string | null; onOpen(symbol: string): void }) {
  const quotes = useCached(caches.stocksQuotes).data;
  const names = new Map((quotes ?? []).map((q) => [q.symbol, q.name] as const));
  const nameOf = (symbol: string) => names.get(symbol) ?? symbol;
  const { most, least } = extremePairs(correlationPairs(data), 3);
  const left = data.symbols.filter((s) => !data.included.includes(s.symbol)).map((s) => nameOf(s.symbol));
  const measured = data.symbols.filter((s) => s.prices !== null).length;
  const toss = data.symbols.filter((s) => s.prices === 'toss').map((s) => nameOf(s.symbol));
  const prices = toss.length === 0
    ? '야후 수정 종가로 잽니다.'
    : toss.length === measured
      ? '야후 일봉이 없어 토스 종가(분할·배당 미반영)로 잽니다.'
      : `야후 수정 종가로 재고, 야후 일봉이 모자란 종목은 토스 종가(분할·배당 미반영)로 잽니다: ${toss.join(', ')}.`;

  return (
    <div className="stocks-corr-body">
      {data.included.length < 2 ? (
        <CardState kind="empty">
          {data.minReturns}거래일 넘게 일봉이 겹치는 종목이 두 개 이상이어야 분산을 잴 수 있습니다.
        </CardState>
      ) : (
        <dl className="stocks-corr-stats">
          <div>
            <dt>실효 종목 수</dt>
            <dd><strong>{effectiveText(data.effectiveBets)}</strong> <span className="stocks-sub">/ {data.included.length}종목</span></dd>
            <dd className="stocks-sub">상관행렬 고유값으로 센 독립적인 베팅 수</dd>
          </div>
          <div>
            <dt>같은 비중 환산</dt>
            <dd><strong>{effectiveText(data.effectiveCount)}</strong> <span className="stocks-sub">종목</span></dd>
            <dd className="stocks-sub">변동성이 같은 서로 무관한 종목 수</dd>
          </div>
          <div>
            <dt>평균 상관</dt>
            <dd><strong>{correlationText(data.meanCorrelation)}</strong></dd>
            <dd className="stocks-sub">종목 쌍 {data.included.length * (data.included.length - 1) / 2}개의 평균</dd>
          </div>
          <div>
            <dt>첫 공통 요인</dt>
            <dd><strong>{shareText(data.firstFactor)}</strong></dd>
            <dd className="stocks-sub">가장 큰 고유값이 설명하는 몫</dd>
          </div>
        </dl>
      )}
      <div className="stocks-table-wrap">
        <table className="stocks-table stocks-corr-table">
          <thead>
            <tr>
              <th scope="col">종목</th>
              {data.symbols.map((s) => (
                <th key={s.symbol} scope="col" title={nameOf(s.symbol)}>{s.symbol}</th>
              ))}
            </tr>
          </thead>
          <tbody>
            {data.symbols.map((row, i) => (
              <tr key={row.symbol} className={row.symbol === selected ? 'is-selected' : undefined}>
                <th scope="row">
                  <button type="button" className="stocks-row-pick" aria-pressed={row.symbol === selected} onClick={() => onOpen(row.symbol)}>
                    <span className="stocks-name">{nameOf(row.symbol)}</span>
                    <span className="stocks-sub">
                      {row.symbol} · {row.prices === null ? '일봉 없음' : `수익률 ${row.returns}개`}
                    </span>
                  </button>
                </th>
                {data.symbols.map((col, j) => {
                  const value = data.matrix[i]?.[j] ?? null;
                  const count = data.counts[i]?.[j] ?? 0;
                  if (i === j) return <td key={col.symbol} className="is-self">—</td>;
                  const title = value === null
                    ? `${nameOf(row.symbol)} · ${nameOf(col.symbol)}: 겹치는 수익률 ${count}개, ${data.minReturns}개보다 적습니다`
                    : `${nameOf(row.symbol)} · ${nameOf(col.symbol)}: ${correlationText(value)} (겹치는 수익률 ${count}개)`;
                  return (
                    <td key={col.symbol} title={title} style={{ background: correlationShade(value) }}>
                      {correlationText(value)}
                    </td>
                  );
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {most.length > 0 && (
        <div className="stocks-corr-pairs">
          <PairList title="가장 함께 움직인 쌍" pairs={most} nameOf={nameOf} />
          {least.length > 0 && <PairList title="가장 따로 움직인 쌍" pairs={least} nameOf={nameOf} />}
        </div>
      )}
      <p className="stocks-sub">
        {data.from ?? '—'}부터 {data.to ?? '—'}까지 일간 로그 수익률의 상관계수입니다. 두 종목이 모두 거래한 날 사이의 수익률로 재고,
        겹치는 수익률이 {data.minReturns}개보다 적으면 —로 둡니다. 보유 수량이 없어 모든 종목을 같은 비중으로 봅니다. 실효 종목 수는
        상관행렬 고유값 몫의 엔트로피로 센 독립적인 베팅 수이고, 같은 비중 환산은 n ÷ (1 + (n − 1) × 평균 상관)입니다. 한국과 미국은
        장 시간이 달라 같은 날짜의 수익률이 다른 시간대를 담으므로 두 시장 사이 상관은 실제보다 낮게 나옵니다. {prices}
        {left.length > 0 && ` 일봉이 모자라 실효 종목 수에서 뺀 종목: ${left.join(', ')}.`} 과거 상관이 앞으로의 상관을 보장하지 않습니다.
      </p>
    </div>
  );
}

function PairList({ title, pairs, nameOf }: { title: string; pairs: readonly CorrelationPair[]; nameOf(symbol: string): string }) {
  return (
    <div>
      <h3 className="stocks-sub">{title}</h3>
      <ol>
        {pairs.map((p) => (
          <li key={`${p.a}-${p.b}`}>
            {nameOf(p.a)} · {nameOf(p.b)} <strong>{correlationText(p.value)}</strong>
          </li>
        ))}
      </ol>
    </div>
  );
}
