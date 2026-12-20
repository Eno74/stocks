import { useEffect, useState } from 'react';
import { getStockDisclosures } from './api.ts';
import type { StockDisclosure, StockDisclosureKind, StockDisclosureList } from './model.ts';
import { DISCLOSURE_KINDS, disclosureKindLabel, disclosureWhen } from './disclosures.ts';
import { marketOf } from './stocks.ts';
import { formatTime } from '../ui/CacheStatus.tsx';
import { Card, CardState } from '../ui/Card.tsx';

export type DisclosuresState =
  | { symbol: string; kind: 'done'; data: StockDisclosureList }
  | { symbol: string; kind: 'failed'; message: string };

const SOURCE_NAME = { dart: 'DART', edgar: 'SEC EDGAR' } as const;
const TIMING = { pre: '장 시작 전', post: '장 마감 후' } as const;

/**
 * The disclosure timeline of symbol, read again on every tick: the server answers its stored copy and
 * fetches a newer one in the background, so a later read shows it. Null until the first answer.
 */
export function useDisclosures(symbol: string | null, tick: number | null): DisclosuresState | null {
  const [state, setState] = useState<DisclosuresState | null>(null);
  useEffect(() => {
    if (symbol === null) return;
    void tick;
    let current = true;
    getStockDisclosures(symbol).then(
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
 * Filings and earnings releases of one symbol, newest first with the upcoming releases on top, filtered
 * by kind. A past entry's date moves the price chart to that date; its title opens the original filing.
 */
export function DisclosuresCard({ symbol, readHref, state, kinds, onToggle, focus, onFocus, today }: {
  symbol: string;
  /** The 공시·리포트 tab of this symbol, which reads each entry with its summary and the price around it. */
  readHref: string;
  state: DisclosuresState | null;
  kinds: ReadonlySet<StockDisclosureKind>;
  onToggle: (kind: StockDisclosureKind) => void;
  focus: string | null;
  onFocus: (item: StockDisclosure) => void;
  today: string;
}) {
  const data = state?.kind === 'done' ? state.data : null;
  const source = SOURCE_NAME[data?.source ?? (marketOf(symbol) === 'KR' ? 'dart' : 'edgar')];
  const counts = new Map<StockDisclosureKind, number>();
  for (const item of data?.items ?? []) counts.set(item.kind, (counts.get(item.kind) ?? 0) + 1);
  const shown = (data?.items ?? []).filter((item) => kinds.has(item.kind));
  const upcoming = shown.filter((item) => item.date > today || item.estimated);
  const past = shown.filter((item) => !upcoming.includes(item));

  return (
    <Card
      title="공시·실적"
      className="stocks-disclosures"
      meta={data?.fetchedAt == null ? undefined : <span className="stocks-sub">{formatTime(Date.parse(data.fetchedAt))} 수집</span>}
      summary={data === null ? undefined : `${past.length}건${upcoming.length > 0 ? ` · 예정 ${upcoming.length}건` : ''}`}
      actions={<a className="pill pill-quiet" href={readHref}>공시·리포트에서 읽기</a>}
    >
      {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */}
      <div className="stocks-disclosure-filters" role="group" aria-label="공시 유형">
        {DISCLOSURE_KINDS.map(({ kind, label }) => (
          <button
            key={kind}
            type="button"
            className={`stocks-toggle-chip is-kind-${kind}`}
            aria-pressed={kinds.has(kind)}
            onClick={() => onToggle(kind)}
          >
            {label} <span className="stocks-sub">{counts.get(kind) ?? 0}</span>
          </button>
        ))}
      </div>
      {state === null ? (
        <CardState kind="loading">{source}에서 공시를 불러오는 중입니다…</CardState>
      ) : state.kind === 'failed' ? (
        <CardState kind="error">{source}에서 공시를 가져오지 못함{state.message === '' ? '' : ` (${state.message})`}</CardState>
      ) : state.data.status === 'unconfigured' ? (
        <CardState kind="error">DART API 키가 서버에 없어 공시를 가져오지 못함</CardState>
      ) : state.data.status === 'nofiler' ? (
        <CardState kind="empty">
          {source}에 공시하는 회사가 아닙니다{state.data.source === 'dart' ? ' (ETF·펀드·우선주 등)' : ' (ETF·펀드 등)'}.
        </CardState>
      ) : (
        <>
          {state.data.status === 'failed' && (
            <p className="stocks-disclosure-stale" role="status">
              {source}에서 새 공시를 가져오지 못함 · {state.data.fetchedAt === null ? '' : formatTime(Date.parse(state.data.fetchedAt))} 목록입니다.
            </p>
          )}
          {shown.length === 0 ? (
            <CardState kind="empty">
              {state.data.items.length === 0 ? '최근 3년 동안 낸 공시가 없습니다.' : '고른 유형의 공시가 없습니다.'}
            </CardState>
          ) : (
            <ol className="stocks-disclosure-list" aria-label="공시 타임라인">
              {upcoming.map((item) => <DisclosureRow key={item.id} item={item} focused={false} onFocus={null} />)}
              {upcoming.length > 0 && past.length > 0 && <li className="stocks-disclosure-today" aria-hidden="true">오늘</li>}
              {past.map((item) => (
                <DisclosureRow key={item.id} item={item} focused={focus === item.date} onFocus={() => onFocus(item)} />
              ))}
            </ol>
          )}
        </>
      )}
      <p className="stocks-source-note">
        {source === 'DART'
          ? 'OpenDART 공시 목록 · DART는 접수 날짜만 줍니다 · 예상 실적일은 지난해 같은 분기 공시로 추정'
          : 'SEC EDGAR 공시 색인 · 시각은 접수 시각(뉴욕) · 예상 실적일은 지난해 8-K로 추정'}
        {' · 날짜를 누르면 차트에서 그 날을 가리킵니다'}
      </p>
    </Card>
  );
}

function DisclosureRow({ item, focused, onFocus }: { item: StockDisclosure; focused: boolean; onFocus: (() => void) | null }) {
  const when = disclosureWhen(item);
  return (
    <li className={`stocks-disclosure is-kind-${item.kind}${focused ? ' is-focused' : ''}`}>
      {onFocus === null ? (
        <span className="stocks-disclosure-when">{when}</span>
      ) : (
        <button type="button" className="stocks-disclosure-when" aria-pressed={focused} title="차트에서 이 날짜 보기" onClick={onFocus}>
          {when}
        </button>
      )}
      <span className="stocks-disclosure-kind">{disclosureKindLabel(item.kind)}</span>
      {item.url === null ? (
        <span className="stocks-disclosure-title">{item.title}</span>
      ) : (
        <a className="stocks-disclosure-title" href={item.url} target="_blank" rel="noopener noreferrer">{item.title}</a>
      )}
      {(item.estimated || item.timing !== null) && (
        <span className="stocks-sub">
          {[item.estimated ? '예상' : '발표 예정일', item.timing === null ? null : TIMING[item.timing]].filter(Boolean).join(' · ')}
        </span>
      )}
    </li>
  );
}
