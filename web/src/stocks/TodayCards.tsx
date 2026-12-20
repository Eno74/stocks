// The home's lead and 오늘 cards built from what the page already loads: 아침 요약 (the headline and the
// labelled lines over the Discord morning summary's state), 가설 근접 (open theses near their target at
// the price now) and the rail's 새 공시·리포트.
import { useEffect, useState } from 'react';
import { caches } from '../lib/cache.ts';
import { useCached } from '../lib/useCached.ts';
import { Card, CardState } from '../ui/Card.tsx';
import { getMorningSummaryStatus, getRecentFilings, getStockAlerts, getStockTheses } from './api.ts';
import {
  briefingHeadline,
  briefingLines,
  NEAR_WITHIN,
  type NearThesis,
  nearLeftText,
  nearTheses,
  recentFilingSource,
  recentFilingText,
} from './briefing.ts';
import { useLive, withLiveTick } from './live.ts';
import { kstToday } from './marketSchedule.ts';
import type { MorningSummaryStatus, PriceAlert, RecentFilings, StockThesis } from './model.ts';
import type { StockSub } from '../lib/route.ts';
import { THESIS_DIRECTION_LABELS } from './theses.ts';
import { formatPrice } from './stocks.ts';

export type ThesesState = { list: StockThesis[] } | { error: string };
export type RecentState = { data: RecentFilings } | { error: string };

/** The account's theses, read once per visit of the home tab. */
export function useThesisList(): ThesesState | null {
  const [state, setState] = useState<ThesesState | null>(null);
  useEffect(() => {
    let current = true;
    getStockTheses().then(
      (list) => { if (current) setState({ list }); },
      (err: unknown) => { if (current) setState({ error: err instanceof Error ? err.message : '투자 가설을 가져오지 못했습니다.' }); },
    );
    return () => { current = false; };
  }, []);
  return state;
}

/** The watchlist's filings and broker reports of the last week, read once per visit of the home tab. */
export function useRecentFilings(): RecentState | null {
  const [state, setState] = useState<RecentState | null>(null);
  useEffect(() => {
    let current = true;
    getRecentFilings().then(
      (data) => { if (current) setState({ data }); },
      (err: unknown) => { if (current) setState({ error: err instanceof Error ? err.message : '새 공시·리포트를 가져오지 못했습니다.' }); },
    );
    return () => { current = false; };
  }, []);
  return state;
}

/** Open theses near their target at the cached quotes (and any live ticks); null while the theses load or failed. */
export function useNearTheses(theses: ThesesState | null): NearThesis[] | null {
  const quotes = useCached(caches.stocksQuotes).data;
  const live = useLive();
  if (theses === null || 'error' in theses) return null;
  const prices = new Map((quotes ?? []).map((q) => [q.symbol, withLiveTick(q, live.ticks.get(q.symbol)).price] as const));
  return nearTheses(theses.list, prices);
}

/**
 * 가설 근접: open theses within NEAR_WITHIN of their target, nearest first. Each row has what is left to the
 * target (amber once reached), how far the price came from the start, and the target with the thesis' note.
 */
export function ThesisNearCard({ theses, near, onOpen }: {
  theses: ThesesState | null;
  near: readonly NearThesis[] | null;
  onOpen(symbol: string): void;
}) {
  const open = theses !== null && 'list' in theses ? theses.list.filter((t) => t.status === 'open').length : 0;
  const within = Math.round(NEAR_WITHIN * 100);
  return (
    <Card
      title="가설 근접"
      meta={<span className="stocks-sub">{near === null ? `목표까지 ${within}% 이내` : `${near.length}건, 목표까지 ${within}% 이내`}</span>}
      summary={near === null ? undefined : `${near.length}건`}
    >
      {theses === null ? (
        <CardState kind="loading">투자 가설을 불러오는 중입니다…</CardState>
      ) : 'error' in theses ? (
        <CardState kind="error">{theses.error}</CardState>
      ) : near === null || near.length === 0 ? (
        <CardState kind="empty">
          {open === 0 ? '진행 중인 가설이 없습니다. 종목 화면에서 적습니다.' : `진행 중인 가설 ${open}건 가운데 목표까지 ${within}% 안에 든 것이 없습니다.`}
        </CardState>
      ) : (
        <ul className="near-list">
          {near.map(({ thesis, left, progress }) => (
            <li key={thesis.id} className={left === 0 ? 'near-item is-reached' : 'near-item'}>
              <span className="near-row">
                <button type="button" className="near-name" onClick={() => onOpen(thesis.symbol)}>{thesis.name}</button>
                <strong className="near-left num">{nearLeftText(left)}</strong>
              </span>
              <span className="near-bar" aria-hidden="true"><span className="near-fill" style={{ width: `${progress * 100}%` }} /></span>
              <span className="near-note">
                {THESIS_DIRECTION_LABELS[thesis.direction]} 목표 {formatPrice(thesis.targetPrice, thesis.currency)}
                {thesis.note !== '' && `, ${thesis.note}`}
              </span>
            </li>
          ))}
        </ul>
      )}
      <p className="stocks-source-note">지금 가격 기준 · 판정은 그대로 종가로 합니다</p>
    </Card>
  );
}

/**
 * The state of the morning summary: when the newest one went out (its date too when that was not today),
 * when the first will, or that it is off.
 */
export function morningStatusText(status: MorningSummaryStatus, today: string): string {
  if (!status.on) return '디스코드 꺼짐';
  if (status.sentAt === null) return `디스코드 ${status.time} 예정`;
  // Seoul wall time of the send: "2026-12-04T08:30".
  const sent = new Date(Date.parse(status.sentAt) + 9 * 3_600_000).toISOString();
  const day = sent.slice(0, 10) === today ? '' : `${Number(sent.slice(5, 7))}/${Number(sent.slice(8, 10))} `;
  return `디스코드 ${day}${sent.slice(11, 16)} 보냄`;
}

const SEOUL_DAY = new Intl.DateTimeFormat('ko-KR', { month: 'long', day: 'numeric', weekday: 'long', timeZone: 'Asia/Seoul' });

/**
 * 아침 요약, the first thing on the home: a headline sentence (the watchlist's biggest move and the thesis
 * nearest its target) over labelled lines for the US session, today's events, the week's new filings and
 * the alerts, all recomputed from what the page holds now. The meta says whether today's Discord morning
 * summary went out.
 */
export function MorningCard({ near, recent }: { near: readonly NearThesis[] | null; recent: RecentState | null }) {
  const [status, setStatus] = useState<MorningSummaryStatus | null>(null);
  const [alerts, setAlerts] = useState<readonly PriceAlert[] | null>(null);
  const indices = useCached(caches.stocksIndices).data;
  const quotes = useCached(caches.stocksQuotes).data;
  const events = useCached(caches.stocksEvents).data;
  const weather = useCached(caches.stocksWeather).data;
  useEffect(() => {
    let current = true;
    // Either failing leaves its part out; the lines that remain still read.
    getMorningSummaryStatus().then((s) => { if (current) setStatus(s); }, () => {});
    getStockAlerts().then((a) => { if (current) setAlerts(a.alerts); }, () => {});
    return () => { current = false; };
  }, []);
  const now = new Date();
  const today = kstToday(now);
  const recentData = recent !== null && 'data' in recent ? recent.data : null;
  const headline = briefingHeadline({ quotes, near, weather });
  const lines = briefingLines({ now, today, indices, quotes, events: events?.events ?? null, near, alerts, weather, recent: recentData });

  return (
    <Card
      title="아침 요약"
      className="brief"
      meta={
        <>
          <span className="stocks-sub">{SEOUL_DAY.format(now)}</span>
          {status !== null && <span className="stocks-sub">{morningStatusText(status, today)}</span>}
        </>
      }
      summary={headline ?? undefined}
    >
      <p className="brief-headline">
        {headline ?? (quotes === null || quotes.length > 0 ? '시세를 받으면 오늘의 요약 문장을 씁니다.' : '관심 종목을 추가하면 그 시세로 요약 문장을 씁니다.')}
      </p>
      <dl className="brief-lines">
        {lines.map((line) => (
          <div key={line.label}>
            <dt>{line.label}</dt>
            <dd>{line.text}</dd>
          </div>
        ))}
      </dl>
      <p className="stocks-source-note">문장은 디스코드 아침 요약과 같은 자료(지금의 시세·일정·가설·공시)로 다시 씁니다.</p>
    </Card>
  );
}

/**
 * 새 공시·리포트 under the watchlist rail: the last week's filings and broker report changes of the
 * watchlist, newest first. A row opens the symbol's filings sub-tab (a report its value sub-tab).
 */
export function RecentFilingsCard({ recent, limit, onOpen }: {
  recent: RecentState | null;
  /** Rows shown; the rail keeps room for the watchlist above. */
  limit?: number;
  onOpen(symbol: string, sub: StockSub): void;
}) {
  const data = recent !== null && 'data' in recent ? recent.data : null;
  return (
    <Card
      title="새 공시·리포트"
      className="recent"
      meta={<span className="stocks-sub">지난 7일{data === null ? '' : ` ${data.items.length}건`}</span>}
      summary={data === null ? undefined : `${data.items.length}건`}
    >
      {recent === null ? (
        <CardState kind="loading">불러오는 중입니다…</CardState>
      ) : 'error' in recent ? (
        <CardState kind="error">{recent.error}</CardState>
      ) : recent.data.items.length === 0 ? (
        <CardState kind="empty">
          {!recent.data.dart && !recent.data.consensus
            ? '공시(DART 키)와 증권사 리포트(한국투자증권 키)가 서버에 설정되지 않아 미국 공시만 모읍니다. 지난 7일 동안 들어온 것이 없습니다.'
            : '지난 7일 동안 들어온 공시·리포트가 없습니다.'}
        </CardState>
      ) : (
        <ul className="recent-list">
          {recent.data.items.slice(0, limit).map((item) => (
            <li key={`${item.symbol}|${item.filing?.id ?? 'reports'}|${item.date}`} className="recent-item">
              <button type="button" className="recent-open" onClick={() => onOpen(item.symbol, item.filing !== null ? 'filings' : 'value')}>
                {recentFilingText(item)}
              </button>
              <span className="recent-source">
                {recentFilingSource(item)}, {Number(item.date.slice(5, 7))}/{Number(item.date.slice(8, 10))}
              </span>
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}
