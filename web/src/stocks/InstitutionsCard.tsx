import { useEffect, useState } from 'react';
import { getStockInstitutions } from './api.ts';
import { caches } from '../lib/cache.ts';
import type { InstitutionHolding, InstitutionManager, StockInstitutions } from './model.ts';
import {
  formatPoints,
  formatWeight,
  holdingLabel,
  securityLabel,
  holdingSizeText,
  lagDays,
  latestPeriod,
  quarterName,
  shareChangeText,
  watchlistPositions,
  weightChange,
} from './institutions.ts';
import { formatLargeAmount } from '../lib/format.ts';
import { toneOf } from './stocks.ts';
import { useCached } from '../lib/useCached.ts';
import { formatTime } from '../ui/CacheStatus.tsx';
import { Card, CardState } from '../ui/Card.tsx';

export type InstitutionsState = { key: string; data: StockInstitutions } | { key: string; error: string };

/** Positions shown before "더 보기". */
const FIRST_ROWS = 12;
/** While a manager's filings or SEC's company names are still being read the card asks again this often. */
const PENDING_POLL_MS = 10_000;

/**
 * The followed managers' 13F holdings, read again when the watchlist changes, and every few seconds while
 * the server is still reading filings or the company names the watchlist is matched with.
 */
export function useInstitutions(): InstitutionsState | null {
  const key = useCached(caches.stocksWatchlist).data?.join(',') ?? '';
  const [state, setState] = useState<InstitutionsState | null>(null);
  const [poll, setPoll] = useState(0);
  const reading = state !== null && 'data' in state && state.data.configured &&
    (!state.data.matched || state.data.managers.some((m) => m.status === 'pending' || m.pending > 0));
  useEffect(() => {
    void poll;
    let current = true;
    getStockInstitutions().then(
      (data) => { if (current) setState({ key, data }); },
      (err: unknown) => {
        if (current) setState({ key, error: err instanceof Error ? err.message : '13F 보유를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [key, poll]);
  // Each poll arms the next one while something is still being read.
  useEffect(() => {
    void poll;
    if (!reading) return;
    const timer = window.setTimeout(() => setPoll((n) => n + 1), PENDING_POLL_MS);
    return () => window.clearTimeout(timer);
  }, [reading, poll]);
  return state?.key === key ? state : null;
}

/**
 * 13F 기관 보유 card of the stocks home: the quarterly SEC 13F positions of the followed investment managers
 * with their weight changes, and which of them hold a US watchlist symbol.
 */
export function InstitutionsCard({ selected, onOpen }: { selected: string | null; onOpen(symbol: string): void }) {
  const state = useInstitutions();
  const [cik, setCik] = useState<number | null>(null);
  const managers = state !== null && 'data' in state ? state.data.managers : [];
  const shown = managers.find((m) => m.cik === cik) ?? managers[0];
  const period = latestPeriod(managers);

  return (
    <Card
      title="13F 기관 보유"
      className="stocks-institutions"
      meta={<span className="stocks-sub">SEC 13F · 분기 말 보유를 45일 안에 공개 · 지금 보유와 다를 수 있음</span>}
      summary={period === null ? undefined : quarterName(period)}
      toolbar={managers.length > 1 ? (
        /* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */
        <div className="stocks-segment" role="group" aria-label="기관">
          {managers.map((m) => (
            <button key={m.cik} type="button" aria-pressed={m.cik === shown?.cik} onClick={() => setCik(m.cik)}>{m.name}</button>
          ))}
        </div>
      ) : undefined}
    >
      {state === null ? (
        <CardState kind="loading">13F 보유를 불러오는 중입니다…</CardState>
      ) : 'error' in state ? (
        <CardState kind="error">{state.error}</CardState>
      ) : !state.data.configured ? (
        <CardState kind="empty">따르는 기관이 없습니다(서버의 STOCKS_13F_MANAGERS가 비어 있음).</CardState>
      ) : (
        <div className="stocks-institutions-body">
          <WatchlistHolders data={state.data} selected={selected} onOpen={onOpen} />
          {shown !== undefined && <ManagerHoldings key={shown.cik} manager={shown} onOpen={onOpen} />}
        </div>
      )}
      <p className="stocks-source-note">
        SEC Form 13F-HR 정보표(정정·추가 보고 반영)의 분기 말 롱 포지션 · 같은 증권의 여러 줄은 합침 · 옵션은 기초자산 평가액 ·
        비중은 그 분기 보고 총액 대비 · 관심 종목(미국)은 SEC 회사 이름으로 대조해 틀리거나 빠질 수 있음
      </p>
    </Card>
  );
}

/**
 * 13F 기관 보유 card of the stock tab (US): which followed managers reported this symbol in their newest
 * two quarters, with its weight and the change against the quarter before. Watchlist symbols only, as the
 * server matches the reported issuers to the watchlist by name.
 */
export function SymbolInstitutionsCard({ symbol }: { symbol: string }) {
  const state = useInstitutions();
  const watchlist = useCached(caches.stocksWatchlist).data;
  const data = state !== null && 'data' in state ? state.data : null;
  const rows = data === null ? [] : watchlistPositions(data.managers).filter((p) => p.symbol === symbol);
  const period = data === null ? null : latestPeriod(data.managers);

  return (
    <Card
      title="13F 기관 보유"
      meta={<span className="stocks-sub">이 종목{period === null ? '' : ` · ${quarterName(period)}`} · SEC 13F</span>}
      summary={data === null ? undefined : rows.length === 0 ? '보고한 기관 없음' : `${rows.length}곳 보고`}
    >
      {state === null ? (
        <CardState kind="loading">13F 보유를 불러오는 중입니다…</CardState>
      ) : 'error' in state ? (
        <CardState kind="error">{state.error}</CardState>
      ) : !state.data.configured ? (
        <CardState kind="empty">따르는 기관이 없습니다(서버의 STOCKS_13F_MANAGERS가 비어 있음).</CardState>
      ) : watchlist !== null && !watchlist.includes(symbol) ? (
        <p className="card-note">관심 종목만 13F 보고와 대조합니다. ☆로 관심 종목에 넣으면 보입니다.</p>
      ) : !state.data.matched ? (
        <CardState kind="loading">SEC 회사 이름을 받는 중이라 아직 대조하지 못했습니다…</CardState>
      ) : rows.length === 0 ? (
        <CardState kind="empty">따르는 기관의 최근 두 분기 보고에 이 종목이 없습니다.</CardState>
      ) : (
        <div className="stocks-table-wrap">
          <table className="stocks-table" aria-label="이 종목을 보고한 기관">
            <thead>
              <tr>
                <th scope="col">따르는 기관</th>
                <th scope="col">비중</th>
                <th scope="col">변화</th>
                <th scope="col">구분</th>
              </tr>
            </thead>
            <tbody>
              {rows.map(({ cik, manager, holding }) => {
                const change = weightChange(holding);
                return (
                  <tr key={`${cik}|${holding.cusip}|${holding.putCall}`}>
                    <td>
                      {manager}
                      {holding.putCall !== '' && <span className="stocks-reaction-note">{securityLabel(holding)}</span>}
                    </td>
                    <td>{holding.change === 'exited' ? '—' : formatWeight(holding.weights[0] ?? null)}</td>
                    <td className={`stock-${toneOf(change)}`}>{change === null ? '—' : formatPoints(change)}</td>
                    <td>{shareChangeText(holding) || holdingSizeText(holding)}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      <p className="stocks-source-note">비중은 그 기관의 분기 보고 총액 대비 · 분기 말 보유를 45일 안에 공개해 지금 보유와 다를 수 있음</p>
    </Card>
  );
}

function WatchlistHolders({ data, selected, onOpen }: { data: StockInstitutions; selected: string | null; onOpen(symbol: string): void }) {
  const quotes = useCached(caches.stocksQuotes).data;
  const names = new Map((quotes ?? []).map((q) => [q.symbol, q.name] as const));
  const rows = watchlistPositions(data.managers);
  return (
    <section className="stocks-institutions-part" aria-label="관심 종목을 보고한 기관">
      <h3 className="stocks-institutions-head">관심 종목을 보고한 기관</h3>
      {!data.matched ? (
        <CardState kind="loading">SEC 회사 이름을 받는 중이라 관심 종목을 아직 대조하지 못했습니다…</CardState>
      ) : rows.length === 0 ? (
        <CardState kind="empty">따르는 기관의 최근 두 분기 보고에 관심 종목(미국)이 없습니다.</CardState>
      ) : (
        <div className="stocks-table-wrap">
          <table className="stocks-table stocks-institutions-table" aria-label="관심 종목을 보고한 기관">
            <thead>
              <tr>
                <th scope="col">종목</th>
                <th scope="col" className="is-left">기관 · 증권</th>
                <th scope="col">비중</th>
                <th scope="col">전 분기 대비</th>
                <th scope="col">주식 수 변화</th>
              </tr>
            </thead>
            <tbody>
              {rows.map(({ symbol, cik, manager, holding }) => {
                const change = weightChange(holding);
                return (
                  // The name button is the keyboard path; its click bubbles to the row.
                  <tr key={`${symbol}|${cik}|${holding.cusip}|${holding.putCall}`} className={symbol === selected ? 'is-selected' : undefined}
                    onClick={() => onOpen(symbol)}>
                    <td>
                      <button type="button" className="stocks-row-pick" aria-pressed={symbol === selected}>
                        <span className="stocks-name">{names.get(symbol) ?? symbol}</span>
                        <span className="stocks-sub">{symbol}</span>
                      </button>
                    </td>
                    <td className="is-left">
                      {manager}
                      <span className="stocks-reaction-note">{holdingLabel(holding)}</span>
                    </td>
                    <td>{holding.change === 'exited' ? '—' : formatWeight(holding.weights[0] ?? null)}</td>
                    <td className={`stock-${toneOf(change)}`}>{change === null ? '—' : formatPoints(change)}</td>
                    <td>{shareChangeText(holding) || holdingSizeText(holding)}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

function ManagerHoldings({ manager, onOpen }: { manager: InstitutionManager; onOpen(symbol: string): void }) {
  const [all, setAll] = useState(false);
  const latest = manager.quarters[0];
  if (manager.status === 'pending' || (latest === undefined && manager.pending > 0)) {
    return <CardState kind="loading">SEC에서 {manager.name}의 13F 보고를 읽는 중입니다…</CardState>;
  }
  if (latest === undefined) {
    return manager.status === 'failed' ? (
      <CardState kind="error">{manager.name}의 13F 보고를 가져오지 못함</CardState>
    ) : (
      <CardState kind="empty">{manager.name}: SEC에 최근 13F 보고가 없습니다(CIK {manager.cik}).</CardState>
    );
  }
  const shown = all ? manager.holdings : manager.holdings.slice(0, FIRST_ROWS);
  const periods = manager.quarters.map((q) => q.period);
  return (
    <section className="stocks-institutions-part" aria-label={`${manager.name} 보유`}>
      <h3 className="stocks-institutions-head">{manager.name}</h3>
      {manager.status === 'failed' && (
        <p className="stocks-disclosure-stale" role="status">
          새 보고를 가져오지 못함{manager.fetchedAt === null ? '' : ` · ${formatTime(Date.parse(manager.fetchedAt))} 목록입니다`}.
        </p>
      )}
      {manager.pending > 0 && <p className="stocks-sub" role="status">보고 {manager.pending}건을 더 읽는 중입니다…</p>}
      <p className="stocks-institutions-lag">
        <strong>{latest.period}</strong> 분기 말 보유 ·{' '}
        {latest.url === '' ? `${latest.filed} 공개` : (
          <a className="stocks-insiders-filing" href={latest.url} target="_blank" rel="noopener noreferrer">{latest.filed} 공개</a>
        )}
        ({lagDays(latest.period, latest.filed)}일 뒤){latest.amendedAt !== null && ` · ${latest.amendedAt} 정정 반영`} · 총{' '}
        {formatLargeAmount(latest.value, 'USD')} · {latest.positions}종목
        {manager.nextPeriod !== null && manager.nextDue !== null && (
          <span className="stocks-sub">다음 보고({manager.nextPeriod} 분기 말 보유)는 {manager.nextDue}까지 나옵니다(주말이면 다음 영업일).</span>
        )}
      </p>
      <div className="stocks-table-wrap">
        <table className="stocks-table stocks-institutions-table stocks-institutions-holdings" aria-label={`${manager.name} 보유 종목`}>
          <thead>
            <tr>
              <th scope="col">#</th>
              <th scope="col" className="is-left">종목</th>
              <th scope="col">비중</th>
              <th scope="col">전 분기 대비</th>
              <th scope="col">주식 수</th>
              <th scope="col">평가액</th>
            </tr>
          </thead>
          <tbody>
            {shown.map((h) => <HoldingRow key={`${h.cusip}|${h.putCall}`} holding={h} periods={periods} onOpen={onOpen} />)}
          </tbody>
        </table>
      </div>
      {!all && manager.holdings.length > shown.length && (
        <button type="button" className="pill pill-quiet stocks-institutions-more" onClick={() => setAll(true)}>
          {manager.holdings.length - shown.length}종목 더 보기
        </button>
      )}
      {manager.exited.length > 0 && (
        <p className="stocks-sub">
          전 분기({manager.quarters[1]?.period}) 뒤 전량 매도:{' '}
          {manager.exited.map((h) => `${holdingLabel(h)} ${formatWeight(h.weights[1] ?? null)}`).join(', ')}
        </p>
      )}
    </section>
  );
}

function HoldingRow({ holding, periods, onOpen }: { holding: InstitutionHolding; periods: readonly string[]; onOpen(symbol: string): void }) {
  const change = weightChange(holding);
  const history = periods.map((p, i) => `${p} ${formatWeight(holding.weights[i] ?? null)}`).join(' · ');
  return (
    <tr className={holding.symbols.length > 0 ? 'is-watchlist' : undefined}>
      <td>{holding.rank}</td>
      <td className="is-left">
        {holding.issuer}
        {holding.symbols.map((symbol) => (
          <button key={symbol} type="button" className="stocks-institutions-symbol" onClick={() => onOpen(symbol)} title="종목 탭 열기">
            {symbol}
          </button>
        ))}
        <span className="stocks-reaction-note">
          {securityLabel(holding)}
        </span>
      </td>
      <td title={history}>{formatWeight(holding.weights[0] ?? null)}</td>
      <td className={`stock-${toneOf(change)}`} title={history}>{change === null ? '—' : formatPoints(change)}</td>
      <td>
        {holdingSizeText(holding)}
        {holding.change !== '' && <span className="stocks-reaction-note">{shareChangeText(holding)}</span>}
      </td>
      <td>{formatLargeAmount(holding.value, 'USD')}</td>
    </tr>
  );
}
