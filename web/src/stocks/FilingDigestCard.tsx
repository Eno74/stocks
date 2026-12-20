import { useEffect, useState } from 'react';
import { getStockFilingDigests } from './api.ts';
import type { StockFilingDigest, StockFilingDigests } from './model.ts';
import { marketOf } from './stocks.ts';
import { Card, CardState } from '../ui/Card.tsx';

type State =
  | { symbol: string; kind: 'done'; data: StockFilingDigests }
  | { symbol: string; kind: 'failed'; message: string };

/** Originals listed under one summary; the rest are counted. */
const LINKS_SHOWN = 5;

/** The summaries of symbol, read again on every tick: the daily run adds one in the morning. */
function useFilingDigests(symbol: string, tick: number | null): State | null {
  const [state, setState] = useState<State | null>(null);
  useEffect(() => {
    void tick;
    let current = true;
    getStockFilingDigests(symbol).then(
      (data) => { if (current) setState({ symbol, kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ symbol, kind: 'failed', message: err instanceof Error ? err.message : '' });
      },
    );
    return () => { current = false; };
  }, [symbol, tick]);
  return state?.symbol === symbol ? state : null;
}

/**
 * AI 요약: what DeepSeek wrote, once a day, from the titles of this symbol's new filings, with links to
 * the originals it read. Labelled as AI and as fallible: the originals are the source.
 */
export function FilingDigestCard({ symbol, tick }: { symbol: string; tick: number | null }) {
  const state = useFilingDigests(symbol, tick);
  return (
    <Card
      title="AI 요약"
      className="stocks-digest"
      meta={<span className="stocks-sub">새 공시 · 하루 한 번</span>}
      summary={state?.kind === 'done' ? `${state.data.items.length}건` : undefined}
    >
      {state === null ? (
        <CardState kind="loading">AI 요약을 불러오는 중입니다…</CardState>
      ) : state.kind === 'failed' ? (
        <CardState kind="error">AI 요약을 가져오지 못함{state.message === '' ? '' : ` (${state.message})`}</CardState>
      ) : (
        <>
          {state.data.status === 'unconfigured' && state.data.items.length > 0 && (
            <p className="stocks-disclosure-stale" role="status">서버에 DeepSeek 키가 없어 새 요약은 쓰지 않습니다.</p>
          )}
          {state.data.items.length === 0 ? (
            <CardState kind="empty">{digestEmptyText(symbol, state.data)}</CardState>
          ) : (
            <ol className="stocks-digest-list" aria-label="AI 공시 요약">
              {state.data.items.map((item) => <DigestItem key={item.createdAt} item={item} />)}
            </ol>
          )}
        </>
      )}
      <p className="stocks-source-note">
        DeepSeek이 공시의 날짜·유형·제목만 보고 쓴 요약입니다. 본문은 읽지 않아 틀리거나 빠진 내용이 있을 수 있으니 원문을 확인하세요 · 투자 권유가 아닙니다
      </p>
    </Card>
  );
}

/** Why a symbol has no AI summary yet. */
export function digestEmptyText(symbol: string, data: StockFilingDigests): string {
  if (data.status === 'unconfigured') return '서버에 DeepSeek 키가 없어 AI 요약이 꺼져 있습니다.';
  if (!data.covered) {
    return marketOf(symbol) === 'KR'
      ? '관심 종목 앞 20개에 든 종목만 요약합니다 (국내 종목은 서버에 DART 키도 있어야 합니다).'
      : '관심 종목 앞 20개에 든 종목만 요약합니다.';
  }
  return '아직 요약이 없습니다. 새 공시가 나오면 다음 날 아침에 요약합니다.';
}

function DigestItem({ item }: { item: StockFilingDigest }) {
  const shown = item.filings.slice(0, LINKS_SHOWN);
  const rest = item.filings.length - shown.length;
  return (
    <li className="stocks-digest-item">
      <p className="stocks-digest-when">
        <time dateTime={item.createdAt}>{item.date}</time> <span className="stocks-sub">· {item.model} · 공시 {item.filings.length}건</span>
      </p>
      <ul className="stocks-digest-lines">
        {item.lines.map((line) => <li key={line}>{line}</li>)}
      </ul>
      {item.filings.length > 0 && (
        <ul className="stocks-digest-sources" aria-label="요약한 공시 원문">
          {shown.map((f) => (
            <li key={f.id}>
              <span className="stocks-sub">{f.date.slice(5).replace('-', '/')}</span>{' '}
              {f.url === null ? (
                <span>{f.form === '' ? f.title : `${f.form} ${f.title}`}</span>
              ) : (
                <a href={f.url} target="_blank" rel="noopener noreferrer">{f.form === '' ? f.title : `${f.form} ${f.title}`}</a>
              )}
            </li>
          ))}
          {rest > 0 && <li className="stocks-sub">외 {rest}건 (공시·실적 카드)</li>}
        </ul>
      )}
    </li>
  );
}
