// The left rail of the home and stock tabs: the watchlist with its search, KR/US groups, live prices and
// half-hour lines. A row opens the symbol in the main column; 편집 swaps the rows for the watchlist editor.
import { useEffect, useState } from 'react';
import { caches } from '../lib/cache.ts';
import { formatKrw, formatUsd } from '../lib/format.ts';
import { isRecord } from '../lib/guards.ts';
import { defineStore } from '../lib/store.ts';
import { useCached, useStore } from '../lib/useCached.ts';
import { Card } from '../ui/Card.tsx';
import { SaveMessage, Toast } from '../ui/SaveStatus.tsx';
import { useLive, useLiveSymbols, withLiveTick } from './live.ts';
import { marketSession } from './marketSchedule.ts';
import type { LiveTick } from './model.ts';
import { FlashPrice } from './StockChange.tsx';
import { StockSearch } from './StockSearch.tsx';
import { loadStockCandles } from './stockCandles.ts';
import { formatRate, marketOf, sparklinePoints, toneOf } from './stocks.ts';
import { useWatchlistEditor } from './useWatchlistEditor.ts';
import { WatchlistPanel } from './WatchlistPanel.tsx';

type MarketFilter = 'all' | 'KR' | 'US';
type RailSort = 'list' | 'change';
interface RailView {
  market: MarketFilter;
  sort: RailSort;
}

const FILTERS: readonly { id: MarketFilter; label: string }[] = [
  { id: 'all', label: '전체' },
  { id: 'KR', label: '국내' },
  { id: 'US', label: '미국' },
];

const GROUPS: readonly { market: 'KR' | 'US'; label: string }[] = [
  { market: 'KR', label: '국내' },
  { market: 'US', label: '미국' },
];

/** The rail's market filter and order, kept on this device. */
const railView = defineStore<RailView>('stocks:rail', { market: 'all', sort: 'list' }, (raw) =>
  isRecord(raw) && FILTERS.some((f) => f.id === raw.market) && (raw.sort === 'list' || raw.sort === 'change')
    ? { market: raw.market as MarketFilter, sort: raw.sort }
    : undefined);

/** Minute closes a row's line draws: the last half hour of the newest session. */
const SPARK_MINUTES = 30;
/** The lines are read again this often; live ticks extend them in between. */
const SPARK_REUSE_MS = 5 * 60_000;

const sparks = new Map<string, { closes: readonly number[]; at: number }>();

/**
 * The last SPARK_MINUTES one-minute closes of each symbol, read on mount and every SPARK_REUSE_MS; kept in
 * memory across the tabs so switching back does not ask again. A symbol whose candles fail has no line.
 */
function useSparks(accountId: number, symbols: readonly string[]): ReadonlyMap<string, readonly number[]> {
  const key = symbols.join(',');
  const [, setVersion] = useState(0);
  useEffect(() => {
    if (key === '') return;
    let current = true;
    const load = () => {
      const now = Date.now();
      for (const symbol of key.split(',')) {
        const id = `${accountId}|${symbol}`;
        const hit = sparks.get(id);
        if (hit !== undefined && now - hit.at < SPARK_REUSE_MS) continue;
        loadStockCandles(accountId, symbol, '1m', 1).then(
          (candles) => {
            sparks.set(id, { closes: candles.slice(-SPARK_MINUTES).map((c) => c.close), at: Date.now() });
            if (current) setVersion((n) => n + 1);
          },
          () => {},
        );
      }
    };
    load();
    const timer = window.setInterval(load, SPARK_REUSE_MS);
    return () => {
      current = false;
      window.clearInterval(timer);
    };
  }, [accountId, key]);
  return new Map(symbols.flatMap((symbol) => {
    const hit = sparks.get(`${accountId}|${symbol}`);
    return hit === undefined ? [] : [[symbol, hit.closes] as const];
  }));
}

/** The line's closes with a newer live price as the last point. */
function withLivePoint(closes: readonly number[] | undefined, tick: LiveTick | undefined): readonly number[] {
  if (closes === undefined) return [];
  return tick === undefined || closes[closes.length - 1] === tick.price ? closes : [...closes.slice(1), tick.price];
}

/** Watchlist rail; `selected` is outlined (none on home), `onOpen` shows a symbol in the main column. */
export function WatchRail({ accountId, selected, note, onOpen }: {
  accountId: number;
  selected: string | null;
  /** What pressing a row does, at the foot of the rail. */
  note: string;
  onOpen(symbol: string): void;
}) {
  const editor = useWatchlistEditor();
  const quotes = useCached(caches.stocksQuotes);
  const view = useStore(railView);
  const [editing, setEditing] = useState(false);
  const { symbols } = editor;
  useLiveSymbols(symbols);
  const live = useLive();
  const lines = useSparks(accountId, symbols);
  const now = new Date();
  const quoteOf = new Map((quotes.data ?? []).map((q) => [q.symbol, q] as const));

  // "/" anywhere outside a text field jumps to the rail's search.
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== '/' || event.metaKey || event.ctrlKey || event.altKey) return;
      const target = event.target as HTMLElement | null;
      if (target?.closest('input, textarea, select, [contenteditable="true"]')) return;
      const input = document.querySelector<HTMLInputElement>('.stocks-rail-search input');
      if (input == null || input.offsetParent === null) return;
      event.preventDefault();
      input.focus();
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, []);

  function add(symbol: string) {
    if (editor.saving || symbols.includes(symbol)) return;
    void editor.commit([...symbols, symbol]);
  }

  const groups = GROUPS.filter((g) => view.market === 'all' || view.market === g.market).map((group) => {
    const rows = symbols.filter((s) => marketOf(s) === group.market).map((symbol) => {
      const cached = quoteOf.get(symbol);
      return { symbol, quote: cached === undefined ? undefined : withLiveTick(cached, live.ticks.get(symbol)) };
    });
    if (view.sort === 'change') {
      rows.sort((a, b) => (b.quote?.changeRate ?? Number.NEGATIVE_INFINITY) - (a.quote?.changeRate ?? Number.NEGATIVE_INFINITY));
    }
    return { ...group, rows, open: marketSession(group.market, now).open };
  });

  return (
    <Card
      as="nav"
      className="stocks-rail"
      bodyClassName="stocks-rail-body"
      title="관심 종목"
      meta={<span className="stocks-sub">{symbols.length}종목 · {live.status === null ? '시세 갱신' : '실시간'}</span>}
    >
      {editing ? (
        <div className="stocks-rail-edit">
          <WatchlistPanel selected={selected} onSelect={onOpen} />
        </div>
      ) : (
        <>
          <div className="stocks-rail-search">
            <StockSearch
              onPick={(result) => add(result.symbol)}
              onOpen={(result) => onOpen(result.symbol)}
              picked={new Set(symbols)}
              clearOnPick
              placeholder="종목 이름·코드 찾기·추가"
              hint="/"
            />
          </div>
          <div className="stocks-rail-filters">
            {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */}
            <div className="stocks-segment" role="group" aria-label="시장">
              {FILTERS.map((f) => (
                <button key={f.id} type="button" aria-pressed={view.market === f.id} onClick={() => railView.set({ ...view, market: f.id })}>
                  {f.label}
                </button>
              ))}
            </div>
            <button
              type="button"
              className="stocks-rail-sort"
              title="눌러서 순서 바꾸기"
              onClick={() => railView.set({ ...view, sort: view.sort === 'list' ? 'change' : 'list' })}
            >
              {view.sort === 'list' ? '등록순' : '등락률순'}
            </button>
          </div>
          {!editor.known ? (
            <p className="card-note">아직 자료를 가져오지 않았습니다.</p>
          ) : symbols.length === 0 ? (
            <p className="card-note">관심 종목이 없습니다. 위 검색창에서 종목을 찾아 추가하세요.</p>
          ) : (
            <div className="stocks-rail-groups">
              {groups.map((group) => group.rows.length > 0 && (
                <section key={group.market} className="stocks-rail-group" aria-label={group.label}>
                  <h3 className="stocks-rail-group-head">
                    {group.label}
                    <span className="stocks-sub stocks-rail-group-note">{group.open ? '장중' : '장 마감'}</span>
                  </h3>
                  <ul className="stocks-rail-rows">
                    {group.rows.map(({ symbol, quote }) => {
                      const points = withLivePoint(lines.get(symbol), live.ticks.get(symbol));
                      const tone = toneOf(quote?.changeRate ?? null);
                      return (
                        <li key={symbol}>
                          <button
                            type="button"
                            className="stocks-rail-row"
                            aria-current={symbol === selected ? 'true' : undefined}
                            onClick={() => onOpen(symbol)}
                          >
                            <span className="stocks-rail-name">
                              <span className="stocks-name">{quote?.name ?? symbol}</span>
                              <span className="stocks-sub stocks-rail-symbol">{symbol}</span>
                            </span>
                            {points.length > 1 ? (
                              <svg className={`stocks-rail-spark stock-${tone}`} viewBox="0 0 60 20" preserveAspectRatio="none" aria-hidden="true">
                                <polyline points={sparklinePoints(points, 60, 20)} vectorEffect="non-scaling-stroke" />
                              </svg>
                            ) : <span className="stocks-rail-spark" />}
                            <span className="stocks-rail-quote">
                              <FlashPrice value={quote?.price ?? null}>{quote === undefined ? '—' : quote.currency === 'KRW' ? formatKrw(quote.price, false) : formatUsd(quote.price)}</FlashPrice>
                              <span className={`stock-${tone}`}>{formatRate(quote?.changeRate ?? null)}</span>
                            </span>
                          </button>
                        </li>
                      );
                    })}
                  </ul>
                </section>
              ))}
            </div>
          )}
        </>
      )}
      <footer className="stocks-rail-foot">
        <span className="stocks-sub stocks-rail-note">{editing ? '끌어서 순서 변경 · 삭제' : note}</span>
        <button type="button" className="stocks-rail-sort" aria-pressed={editing} onClick={() => setEditing((on) => !on)}>
          {editing ? '완료' : '편집'}
        </button>
      </footer>
      {!editing && editor.saving && <Toast>관심 종목을 서버에 저장하는 중입니다…</Toast>}
      {!editing && <SaveMessage state={editor.state} />}
    </Card>
  );
}
