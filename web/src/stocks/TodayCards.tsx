// The home's 오늘 cards built from what the page already loads: 가설 근접 (open theses near their target
// at the price now) and 아침 요약 (the Discord morning summary's status over today's lines).
import { useEffect, useState } from 'react';
import { caches } from '../lib/cache.ts';
import { useCached } from '../lib/useCached.ts';
import { Card, CardState } from '../ui/Card.tsx';
import { getMorningSummaryStatus, getStockAlerts, getStockTheses } from './api.ts';
import { briefingLines, NEAR_WITHIN, type NearThesis, nearTheses } from './briefing.ts';
import { useLive, withLiveTick } from './live.ts';
import { kstToday } from './marketSchedule.ts';
import type { MorningSummaryStatus, PriceAlert, StockThesis } from './model.ts';
import { THESIS_DIRECTION_LABELS } from './theses.ts';
import { formatPrice } from './stocks.ts';

export type ThesesState = { list: StockThesis[] } | { error: string };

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

/** Open theses near their target at the cached quotes (and any live ticks); null while the theses load or failed. */
export function useNearTheses(theses: ThesesState | null): NearThesis[] | null {
  const quotes = useCached(caches.stocksQuotes).data;
  const live = useLive();
  if (theses === null || 'error' in theses) return null;
  const prices = new Map((quotes ?? []).map((q) => [q.symbol, withLiveTick(q, live.ticks.get(q.symbol)).price] as const));
  return nearTheses(theses.list, prices);
}

/** 가설 근접: open theses within NEAR_WITHIN of their target, nearest first, with how far the price came. */
export function ThesisNearCard({ theses, near, onOpen }: {
  theses: ThesesState | null;
  near: readonly NearThesis[] | null;
  onOpen(symbol: string): void;
}) {
  const open = theses !== null && 'list' in theses ? theses.list.filter((t) => t.status === 'open').length : 0;
  return (
    <Card
      title="가설 근접"
      meta={<span className="stocks-sub">목표까지 {Math.round(NEAR_WITHIN * 100)}% 이내</span>}
      summary={near === null ? undefined : `${near.length}건`}
    >
      {theses === null ? (
        <CardState kind="loading">투자 가설을 불러오는 중입니다…</CardState>
      ) : 'error' in theses ? (
        <CardState kind="error">{theses.error}</CardState>
      ) : near === null || near.length === 0 ? (
        <CardState kind="empty">
          {open === 0 ? '진행 중인 가설이 없습니다.' : `진행 중인 가설 ${open}건 가운데 목표까지 ${Math.round(NEAR_WITHIN * 100)}% 안에 든 것이 없습니다.`}
        </CardState>
      ) : (
        <ul className="stocks-near-list">
          {near.map(({ thesis, left, progress }) => (
            <li key={thesis.id}>
              <span className="stocks-near-head">
                <button type="button" className="stocks-row-pick" onClick={() => onOpen(thesis.symbol)}>
                  <span className="stocks-name">{thesis.name}</span>
                </button>
                <span className="stocks-sub">
                  {THESIS_DIRECTION_LABELS[thesis.direction]} · 목표 {formatPrice(thesis.targetPrice, thesis.currency)}
                </span>
                <strong className="stocks-near-left">{left === 0 ? '목표 도달' : `${(left * 100).toFixed(1)}% 남음`}</strong>
              </span>
              <span className="stocks-near-bar" aria-hidden="true">
                <span style={{ width: `${progress * 100}%` }} />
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
 * The title-row text of the morning summary's state: when the newest one went out (its date too when
 * that was not today), when the first will, or that it is off.
 */
export function morningStatusText(status: MorningSummaryStatus, today: string): string {
  if (!status.on) return '디스코드 꺼짐';
  if (status.sentAt === null) return `디스코드 · ${status.time} 예정`;
  // Seoul wall time of the send: "2026-12-04T08:30".
  const sent = new Date(Date.parse(status.sentAt) + 9 * 3_600_000).toISOString();
  const day = sent.slice(0, 10) === today ? '' : `${Number(sent.slice(5, 7))}/${Number(sent.slice(8, 10))} `;
  return `디스코드 · ${day}${sent.slice(11, 16)} 보냄`;
}

/**
 * 아침 요약: whether today's Discord morning summary went out, over three lines recomputed from what the
 * page holds now: the US session overnight, today's events and the theses near target with the price
 * alerts still waiting.
 */
export function MorningCard({ near }: { near: readonly NearThesis[] | null }) {
  const [status, setStatus] = useState<MorningSummaryStatus | null>(null);
  const [alerts, setAlerts] = useState<readonly PriceAlert[] | null>(null);
  const indices = useCached(caches.stocksIndices).data;
  const quotes = useCached(caches.stocksQuotes).data;
  const events = useCached(caches.stocksEvents).data;
  useEffect(() => {
    let current = true;
    // Either failing leaves its part out; the lines that remain still read.
    getMorningSummaryStatus().then((s) => { if (current) setStatus(s); }, () => {});
    getStockAlerts().then((a) => { if (current) setAlerts(a.alerts); }, () => {});
    return () => { current = false; };
  }, []);
  const today = kstToday(new Date());
  const lines = briefingLines({ today, indices, quotes, events: events?.events ?? null, near: near?.length ?? null, alerts });
  const statusText = status === null ? null : morningStatusText(status, today);

  return (
    <Card
      title="아침 요약"
      meta={statusText === null ? undefined : <span className="stocks-sub">{statusText}</span>}
      summary={statusText ?? undefined}
    >
      <ul className="stocks-briefing">
        {lines.map((line) => <li key={line}>{line}</li>)}
      </ul>
      <p className="stocks-source-note">디스코드 아침 요약이 나간 시각 · 줄은 지금 시세·일정·가설로 다시 계산</p>
    </Card>
  );
}
