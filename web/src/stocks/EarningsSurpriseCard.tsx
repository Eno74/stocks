import { useEffect, useState } from 'react';
import { getStockEarningsSurprise } from './api.ts';
import type { EarningsSurprise, StockEarningsSurprise, SurpriseStat } from './model.ts';
import { beatText, epsText, quarterLabel, reportTiming, surpriseText } from './earningsSurprise.ts';
import { toneOf } from './stocks.ts';
import { formatTime } from '../ui/CacheStatus.tsx';
import { Card, CardState } from '../ui/Card.tsx';

type State =
  | { symbol: string; kind: 'done'; data: StockEarningsSurprise }
  | { symbol: string; kind: 'failed'; message: string };

/** While the first fetch runs the card asks again this often. */
const PENDING_POLL_MS = 10_000;

const BASIS_LABELS: Readonly<Record<SurpriseStat['basis'], string>> = { gaap: 'GAAP 실적', adjusted: '조정 실적' };

/** The surprises of symbol, read again on every tick, and every few seconds until the first fetch is stored. */
function useEarningsSurprise(symbol: string, tick: number | null): State | null {
  const [state, setState] = useState<State | null>(null);
  const [poll, setPoll] = useState(0);
  const pending = state?.symbol === symbol && state.kind === 'done' && state.data.tracked && state.data.status === 'pending';
  useEffect(() => {
    void tick;
    void poll;
    let current = true;
    getStockEarningsSurprise(symbol).then(
      (data) => { if (current) setState({ symbol, kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ symbol, kind: 'failed', message: err instanceof Error ? err.message : '실적 서프라이즈를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [symbol, tick, poll]);
  // Each poll arms the next one while the first fetch is still running.
  useEffect(() => {
    void poll;
    if (!pending) return;
    const timer = window.setTimeout(() => setPoll((n) => n + 1), PENDING_POLL_MS);
    return () => window.clearTimeout(timer);
  }, [pending, poll]);
  return state?.symbol === symbol ? state : null;
}

/**
 * 실적 서프라이즈: how far each quarter's EPS of a US watchlist stock came out above or below the analysts'
 * mean estimate, on the GAAP figure filed with SEC and on the adjusted figure as announced.
 */
export function EarningsSurpriseCard({ symbol, tick }: { symbol: string; tick: number | null }) {
  const state = useEarningsSurprise(symbol, tick);
  const uncovered = state?.kind === 'done' && !state.data.covered;
  const adjusted = state?.kind === 'done' ? state.data.stats.find((s) => s.basis === 'adjusted') : undefined;

  return (
    <Card
      title="실적 서프라이즈"
      className="stocks-surprise"
      meta={<span className="stocks-sub">EPS · 예상 대비</span>}
      summary={adjusted === undefined || adjusted.count === 0 ? undefined : `상회 ${adjusted.beat}/${adjusted.count}`}
    >
      {state === null ? (
        <CardState kind="loading">예상치와 실적을 불러오는 중입니다…</CardState>
      ) : state.kind === 'failed' ? (
        <CardState kind="error">실적 서프라이즈를 가져오지 못함{state.message === '' ? '' : ` (${state.message})`}</CardState>
      ) : !state.data.covered ? (
        <CardState kind="empty">국내 종목은 분기 예상치 출처가 없어 다루지 않습니다 (Alpha Vantage는 미국 종목만 다룹니다).</CardState>
      ) : state.data.status === 'unconfigured' ? (
        <CardState kind="error">Alpha Vantage API 키가 서버에 없어 예상치를 모릅니다</CardState>
      ) : !state.data.tracked ? (
        <p className="card-note">관심 종목만 예상치를 받습니다. ☆로 관심 종목에 넣으면 Alpha Vantage와 SEC에서 받아 옵니다.</p>
      ) : state.data.status === 'pending' ? (
        <CardState kind="loading">Alpha Vantage 예상치와 SEC 실적을 받는 중입니다…</CardState>
      ) : state.data.quarters.length === 0 ? (
        <CardState kind="empty">Alpha Vantage에 이 종목의 분기 예상치가 없습니다 (ETF·외국 상장 등).</CardState>
      ) : (
        <SurpriseTables data={state.data} />
      )}
      {!uncovered && (
        <p className="stocks-source-note">
          예상치는 Alpha Vantage의 애널리스트 평균 EPS, GAAP 실적은 SEC EDGAR에 낸 희석 EPS(지금 주식 수 기준으로 분할 반영,
          4분기*는 연간에서 1~3분기를 뺀 값), 조정 실적은 Alpha Vantage가 기록한 발표 EPS입니다 · 예상치는 대개 조정 EPS 기준이라
          GAAP 차이에는 일회성 항목·주식 보상이 섞입니다 · 차이는 (실적 − 예상) ÷ |예상|
        </p>
      )}
    </Card>
  );
}

function SurpriseTables({ data }: { data: StockEarningsSurprise }) {
  return (
    <div className="stocks-reaction-body">
      {data.status === 'failed' && (
        <p className="stocks-disclosure-stale" role="status">
          새 실적을 가져오지 못함{data.estimatesAt === null ? '' : ` · ${formatTime(Date.parse(data.estimatesAt))} 예상치입니다`}.
        </p>
      )}
      <div className="stocks-table-wrap">
        <table className="stocks-table stocks-reaction-table" aria-label="실적 서프라이즈 요약">
          <thead>
            <tr>
              <th scope="col">최근 2년</th>
              <th scope="col">예상 대비</th>
              <th scope="col">평균</th>
              <th scope="col">중앙값</th>
            </tr>
          </thead>
          <tbody>
            {data.stats.map((s) => (
              <tr key={s.basis}>
                <th scope="row">{BASIS_LABELS[s.basis]}</th>
                <td>{beatText(s)}</td>
                <td className={`stock-${toneOf(s.mean)}`}>{surpriseText(s.mean)}</td>
                <td className={`stock-${toneOf(s.median)}`}>{surpriseText(s.median)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="stocks-table-wrap">
        <table className="stocks-table stocks-reaction-table" aria-label="분기별 실적 서프라이즈">
          <thead>
            <tr>
              <th scope="col">분기</th>
              <th scope="col">예상</th>
              <th scope="col">GAAP 실적</th>
              <th scope="col">조정 실적</th>
            </tr>
          </thead>
          <tbody>
            {data.quarters.map((q) => <QuarterRow key={q.quarter} q={q} />)}
          </tbody>
        </table>
      </div>
      <p className="stocks-sub">칸 위 숫자는 EPS, 아래는 예상 대비 차이입니다. GAAP 칸에 올리면 SEC 제출일이 보입니다.</p>
    </div>
  );
}

function QuarterRow({ q }: { q: EarningsSurprise }) {
  const timing = reportTiming(q);
  return (
    <tr>
      <th scope="row">
        {quarterLabel(q.quarter)}
        <span className="stocks-reaction-note">
          {q.date === null ? '발표일 모름' : q.date}
          {timing === '' ? '' : ` ${timing}`}
        </span>
      </th>
      <td>{epsText(q.estimate)}</td>
      <td title={q.actualFiled === null ? 'SEC에 낸 분기 EPS가 아직 없습니다' : `SEC 제출 ${q.actualFiled}`}>
        {epsText(q.actual)}
        {q.actualDerived && <abbr title="연간에서 1~3분기를 뺀 값">*</abbr>}
        <span className="stocks-reaction-note"><span className={`stock-${toneOf(q.actualSurprise)}`}>{surpriseText(q.actualSurprise)}</span></span>
      </td>
      <td>
        {epsText(q.reported)}
        <span className="stocks-reaction-note"><span className={`stock-${toneOf(q.reportedSurprise)}`}>{surpriseText(q.reportedSurprise)}</span></span>
      </td>
    </tr>
  );
}
