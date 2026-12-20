import { useEffect, useMemo, useRef, useState } from 'react';
import { useRailColumn } from '../layout/Workspace.tsx';
import { caches } from '../lib/cache.ts';
import { filingsHash, pushHash } from '../lib/route.ts';
import { useCached } from '../lib/useCached.ts';
import {
  getStockCandles,
  getStockConsensus,
  getStockDisclosures,
  getStockFilingDigests,
  getStockNews,
  getStockQuotes,
  getStockTheses,
} from './api.ts';
import {
  byDay,
  consensusEntries,
  dayLabel,
  FEED_FILTERS,
  FEED_KIND_LABELS,
  FEED_PERIODS,
  type FeedFilter,
  type FeedItem,
  filingEntries,
  isNewItem,
  matchesFilter,
  NEW_DAYS,
  newsEntries,
  sortFeed,
  withinDays,
} from './filingFeed.ts';
import { FilingReader, itemSource, type Loaded, seoulTime } from './FilingReader.tsx';
import { filingTime } from './disclosures.ts';
import { kstToday } from './marketSchedule.ts';
import type { StockConsensus, StockDisclosureList } from './model.ts';

type Result<T> = { data: T } | { error: string };

/** A symbol's timeline and consensus, each loaded or failed. */
type SymbolFeed = { disclosures: Result<StockDisclosureList>; consensus: Result<StockConsensus> };

/** Requests in flight at once while the watchlist loads. */
const PARALLEL = 4;

function settle<T>(promise: Promise<T>): Promise<Result<T>> {
  return promise.then((data) => ({ data }), (err: unknown) => ({ error: err instanceof Error ? err.message : '' }));
}

/** One answer per key, the last key's only; null while it loads. `load` must keep its identity. */
function useLoaded<T>(key: string | null, load: (key: string) => Promise<T>): Loaded<T> {
  const [state, setState] = useState<{ key: string; result: Result<T> } | null>(null);
  useEffect(() => {
    if (key === null) return;
    let current = true;
    void settle(load(key)).then((result) => { if (current) setState({ key, result }); });
    return () => { current = false; };
  }, [key, load]);
  return state !== null && state.key === key ? state.result : null;
}

/**
 * The timeline and consensus of each symbol, each read once while the tab is open, a few at a time. A
 * symbol added later is read then; nothing already asked is asked again.
 */
function useSymbolFeeds(symbols: readonly string[]): ReadonlyMap<string, SymbolFeed> {
  const [feeds, setFeeds] = useState<ReadonlyMap<string, SymbolFeed>>(() => new Map());
  const asked = useRef(new Set<string>());
  // Answers land while the tab is shown; an in-flight read outlives a change of the symbol list.
  const shown = useRef(true);
  useEffect(() => {
    shown.current = true;
    return () => { shown.current = false; };
  }, []);
  const list = symbols.join(',');
  useEffect(() => {
    const queue = list.split(',').filter((s) => s !== '' && !asked.current.has(s));
    for (const symbol of queue) asked.current.add(symbol);
    const next = async () => {
      while (queue.length > 0) {
        const symbol = queue.shift() as string;
        const [disclosures, consensus] = await Promise.all([settle(getStockDisclosures(symbol)), settle(getStockConsensus(symbol))]);
        if (shown.current) setFeeds((current) => new Map(current).set(symbol, { disclosures, consensus }));
      }
    };
    for (let i = 0; i < Math.min(PARALLEL, queue.length); i += 1) void next();
  }, [list]);
  return feeds;
}

const loadNews = (key: string) => getStockNews(key === '' ? undefined : key);
const loadTheses = () => getStockTheses();
const loadDaily = (symbol: string) => getStockCandles(symbol, 'day');
const loadQuote = (symbol: string) => getStockQuotes([symbol]);

/**
 * The 공시·리포트 tab: filters (symbol, kind, period), the entries of the whole watchlist or one symbol by
 * date, and the entry read. `scope` is the symbol (null: the watchlist) and `item` the entry in the hash;
 * a wide screen reads the first entry until one is picked, a phone shows the list until then and the
 * entry alone after.
 */
export function FilingsScreen({ scope, item, onChartAt }: {
  scope: string | null;
  item: string | null;
  onChartAt(symbol: string, date: string): void;
}) {
  const watchlist = useCached(caches.stocksWatchlist).data;
  const quotes = useCached(caches.stocksQuotes).data;
  const wide = useRailColumn();
  const [filter, setFilter] = useState<FeedFilter>('all');
  const [days, setDays] = useState(90);
  const tracked = scope === null || (watchlist?.includes(scope) ?? false);
  // The whole watchlist is read in any case: the picker counts each symbol's new entries.
  const symbols = useMemo(
    () => (scope === null || watchlist?.includes(scope) ? watchlist ?? [] : [scope, ...(watchlist ?? [])]),
    [scope, watchlist],
  );
  const feeds = useSymbolFeeds(symbols);
  const news = useLoaded(scope ?? '', loadNews);
  const theses = useLoaded('', loadTheses);
  const ownQuote = useLoaded(tracked ? null : scope, loadQuote);

  const today = kstToday(new Date());
  const scoped = scope === null ? watchlist ?? [] : [scope];

  const entriesOf = (symbol: string): FeedItem[] => {
    const feed = feeds.get(symbol);
    if (feed === undefined) return [];
    return [
      ...('data' in feed.disclosures ? filingEntries(symbol, feed.disclosures.data.items, today) : []),
      ...('data' in feed.consensus ? consensusEntries(symbol, feed.consensus.data) : []),
    ];
  };
  const scopedSet = new Set(scoped);
  const all = sortFeed([
    ...scoped.flatMap(entriesOf),
    ...(news !== null && 'data' in news ? newsEntries(news.data.items.filter((n) => scopedSet.has(n.symbol))) : []),
  ]);
  const inPeriod = all.filter((it) => withinDays(it, today, days));
  const shown = inPeriod.filter((it) => matchesFilter(it, filter));
  const fresh = (symbol: string) => entriesOf(symbol).filter((it) => isNewItem(it, today)).length;

  const names = new Map<string, string>();
  for (const q of quotes ?? []) names.set(q.symbol, q.name);
  if (ownQuote !== null && 'data' in ownQuote) for (const q of ownQuote.data) names.set(q.symbol, q.name);
  if (news !== null && 'data' in news) for (const n of news.data.items) if (!names.has(n.symbol)) names.set(n.symbol, n.name);
  const nameOf = (symbol: string) => names.get(symbol) ?? symbol;

  const picked = item === null ? null : all.find((it) => it.key === item) ?? null;
  const reading = picked ?? (item === null && wide ? shown[0] ?? null : null);
  const readSymbol = reading?.symbol ?? null;
  const digests = useLoaded(readSymbol, getStockFilingDigests);
  const candles = useLoaded(readSymbol, loadDaily);
  const pending = scoped.filter((s) => !feeds.has(s)).length + (news === null ? 1 : 0);

  // A phone opening an entry starts at its top; back on the list, the entry read is in view again.
  const fromList = useRef(false);
  const lastRead = useRef<string | null>(null);
  useEffect(() => {
    if (wide) return;
    if (item !== null) {
      lastRead.current = item;
      window.scrollTo({ top: 0 });
    } else if (lastRead.current !== null) {
      document.querySelector(`[data-entry="${CSS.escape(lastRead.current)}"]`)?.scrollIntoView({ block: 'center' });
    }
  }, [item, wide]);

  const back = () => {
    if (fromList.current) {
      fromList.current = false;
      history.back();
    } else {
      pushHash(filingsHash(scope));
    }
  };

  const problems: string[] = [];
  const failed = scoped.filter((s) => {
    const feed = feeds.get(s);
    return feed !== undefined && ('error' in feed.disclosures || 'error' in feed.consensus);
  });
  if (failed.length > 0) problems.push(`${failed.map(nameOf).join(', ')}의 공시나 리포트를 가져오지 못했습니다.`);
  if (scoped.some((s) => { const d = feeds.get(s)?.disclosures; return d !== undefined && 'data' in d && d.data.status === 'unconfigured'; })) {
    problems.push('DART API 키가 서버에 없어 국내 공시를 읽지 못합니다.');
  }
  const stale = scoped.filter((s) => { const d = feeds.get(s)?.disclosures; return d !== undefined && 'data' in d && d.data.status === 'failed'; });
  if (stale.length > 0) problems.push(`${stale.map(nameOf).join(', ')}의 새 공시를 가져오지 못해 저장된 목록을 보입니다.`);
  if (news !== null && 'error' in news) problems.push(`뉴스를 가져오지 못했습니다${news.error === '' ? '' : ` (${news.error})`}.`);
  else if (news !== null && !news.data.configured) problems.push('뉴스 제목을 주는 한국투자증권 Open API 키가 서버에 없습니다.');

  const others = (watchlist ?? []).filter((s) => s !== scope).map((s) => ({ symbol: s, count: fresh(s) })).filter((s) => s.count > 0);
  const newCount = shown.filter((it) => isNewItem(it, today)).length;
  const title = scope === null ? '관심종목 전체' : nameOf(scope);

  return (
    <div className={item === null ? 'filings' : 'filings is-reading'}>
      <aside className="filings-filter" aria-label="자료 거르기">
        <label className="filings-picker">
          <span className="sr-only">종목</span>
          <select value={scope ?? ''} onChange={(event) => pushHash(filingsHash(event.target.value === '' ? null : event.target.value))}>
            <option value="">관심종목 전체</option>
            {scope !== null && !tracked && <option value={scope}>{nameOf(scope)}</option>}
            {(watchlist ?? []).map((s) => {
              const count = fresh(s);
              return <option key={s} value={s}>{nameOf(s)}{count > 0 ? ` · 새 ${count}` : ''}</option>;
            })}
          </select>
          <svg viewBox="0 0 12 12" aria-hidden="true"><path d="m3 4.5 3 3 3-3" fill="none" stroke="currentColor" strokeWidth="1.5" /></svg>
        </label>
        <div className="filings-groups">
          <fieldset className="filings-group">
            <legend>종류</legend>
            {FEED_FILTERS.map((option) => (
              <button key={option.id} type="button" className={option.nested ? 'filings-opt is-nested' : 'filings-opt'}
                aria-pressed={filter === option.id} onClick={() => setFilter(option.id)}>
                <span>{option.label}</span>
                <span className="filings-count">{inPeriod.filter((it) => matchesFilter(it, option.id)).length}</span>
              </button>
            ))}
          </fieldset>
          <fieldset className="filings-group">
            <legend>기간</legend>
            <div className="stocks-segment filings-days">
              {FEED_PERIODS.map((p) => (
                <button key={p.days} type="button" aria-pressed={days === p.days} onClick={() => setDays(p.days)}>{p.label}</button>
              ))}
            </div>
          </fieldset>
          {others.length > 0 && (
            <nav className="filings-group filings-others" aria-labelledby="filings-others-h">
              <h2 id="filings-others-h">{scope === null ? '종목별 새 자료' : '다른 관심종목의 새 자료'}</h2>
              {others.map((o) => (
                <a key={o.symbol} className="filings-opt" href={filingsHash(o.symbol)}>
                  <span>{nameOf(o.symbol)}</span>
                  <span className="filings-count is-new">{o.count}</span>
                </a>
              ))}
              <p className="filings-hint">지난 {NEW_DAYS}일의 공시와 증권사 리포트</p>
            </nav>
          )}
        </div>
      </aside>
      <section className="filings-list" aria-labelledby="filings-list-h">
        <header className="filings-list-head">
          <h2 id="filings-list-h">{title} 자료</h2>
          <span className="filings-list-count">{pending > 0 ? '불러오는 중…' : newCount > 0 ? `새로 들어온 것 ${newCount}건` : `${shown.length}건`}</span>
        </header>
        {watchlist === null ? (
          <p className="filings-empty">관심 종목을 불러오는 중입니다…</p>
        ) : scope === null && watchlist.length === 0 ? (
          <p className="filings-empty">관심 종목이 없습니다. 검색창에서 종목을 찾아 관심 종목에 넣으면 그 공시·리포트가 여기 모입니다.</p>
        ) : shown.length === 0 ? (
          <p className="filings-empty">
            {pending > 0 ? '공시와 리포트를 불러오는 중입니다…' : `${FEED_PERIODS.find((p) => p.days === days)?.label ?? ''} 동안 고른 종류의 자료가 없습니다.`}
          </p>
        ) : (
          byDay(shown).map((day) => (
            <div key={day.date} className="filings-day">
              <h3 className="filings-day-label">{dayLabel(day.date, today)}</h3>
              {day.items.map((it) => (
                <a key={it.key} data-entry={it.key} href={filingsHash(scope, it.key)}
                  className={isNewItem(it, today) ? 'filings-item is-new' : 'filings-item'}
                  aria-current={reading?.key === it.key ? 'true' : undefined}
                  onClick={() => { fromList.current = true; }}>
                  <span className="filings-item-kind">{FEED_KIND_LABELS[it.kind]}</span>
                  <span className="filings-item-title">{it.title}</span>
                  <span className="filings-item-meta">
                    {scope === null && <span>{nameOf(it.symbol)}</span>}
                    <span>{itemSource(it)}</span>
                    {it.filing !== null && filingTime(it.filing) !== null && <span>{filingTime(it.filing)}</span>}
                    {it.news !== null && <span>{seoulTime(it.news.at)}</span>}
                  </span>
                </a>
              ))}
            </div>
          ))
        )}
        {problems.map((p) => <p key={p} className="filings-problem" role="status">{p}</p>)}
        <p className="stocks-source-note filings-sources">
          OpenDART·SEC EDGAR 공시 목록 · 한국투자증권 Open API 투자의견·목표주가와 뉴스 제목(최근 14일) · 공시는 예정된 실적일을 빼고 접수된 것만
        </p>
      </section>
      {reading !== null ? (
        <FilingReader
          key={reading.key}
          item={reading}
          name={nameOf(reading.symbol)}
          related={entriesOf(reading.symbol)}
          digests={digests}
          candles={candles}
          consensus={feeds.get(reading.symbol)?.consensus ?? null}
          theses={theses}
          price={quotes?.find((q) => q.symbol === reading.symbol)?.price ?? null}
          tracked={watchlist?.includes(reading.symbol) ?? false}
          onChartAt={onChartAt}
          onBack={back}
        />
      ) : (
        <div className="filings-reader is-empty">
          <p className="filings-empty">
            {item !== null && pending > 0 ? '자료를 불러오는 중입니다…'
              : item !== null ? '이 자료를 찾지 못했습니다. 3개월보다 오래됐거나 관심 종목에서 빠진 종목일 수 있습니다.'
              : '목록에서 자료를 고르면 여기에서 읽습니다.'}
          </p>
          {item !== null && <button type="button" className="pill pill-quiet filings-back" onClick={back}>목록</button>}
        </div>
      )}
    </div>
  );
}
