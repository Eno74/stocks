import { useEffect, useState } from 'react';
import { getStockValuation } from './api.ts';
import type { StockValuation, ValuationBand, ValuationMetric, ValuationMetricId } from './model.ts';
import {
  bandOf,
  barRange,
  METRIC_LABELS,
  missingText,
  multipleText,
  quarterText,
  rankText,
  rankTone,
  trendSegments,
  windowSeries,
} from './valuation.ts';
import { formatTime } from '../ui/CacheStatus.tsx';
import { Card, CardState } from '../ui/Card.tsx';

export type ValuationState =
  | { symbol: string; kind: 'done'; data: StockValuation }
  | { symbol: string; kind: 'failed'; message: string };

/** While the first fetch runs the card asks again this often. */
const PENDING_POLL_MS = 10_000;

const WINDOWS = [5, 10] as const;
type Window = (typeof WINDOWS)[number];

export const VALUATION_SOURCE_NOTE: Readonly<Record<StockValuation['source'], string>> = {
  edgar: 'SEC EDGAR XBRL(10-K·10-Q)',
  dart: 'OpenDART 분기·반기·사업보고서(연결 우선, 12월 결산 기준 분기)',
};

/**
 * The bands and stored quarters of symbol for the value sub-tab's cards, read again on every tick, and
 * every few seconds until the first fetch is stored; null symbol loads nothing.
 */
export function useValuation(symbol: string | null, tick: number | null): ValuationState | null {
  const [state, setState] = useState<ValuationState | null>(null);
  const [poll, setPoll] = useState(0);
  const pending = state?.symbol === symbol && state.kind === 'done' && state.data.tracked && state.data.status === 'pending';
  useEffect(() => {
    if (symbol === null) return;
    void tick;
    void poll;
    let current = true;
    getStockValuation(symbol).then(
      (data) => { if (current) setState({ symbol, kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ symbol, kind: 'failed', message: err instanceof Error ? err.message : '멀티플 밴드를 가져오지 못했습니다.' });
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
  return state !== null && state.symbol === symbol ? state : null;
}

/**
 * 멀티플 밴드: a watchlist stock's PER, PBR, PSR and EV/EBITDA today against where they stood every trading day
 * of the last five or ten years, from its filed statements and the stored closes.
 */
export function ValuationCard({ state }: { state: ValuationState | null }) {
  const [years, setYears] = useState<Window>(5);
  const data = state?.kind === 'done' ? state.data : null;
  const per = data?.metrics.find((m) => m.id === 'per');

  return (
    <Card
      title="멀티플 밴드"
      className="stocks-valuation"
      meta={<span className="stocks-sub">공시 재무 · 저장된 종가 · {years}년</span>}
      summary={per?.current == null ? undefined : `PER ${multipleText(per.current)} · ${rankText(bandOf(per, 5)?.rank ?? null)}`}
      toolbar={
        /* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */
        <div className="stocks-segment" role="group" aria-label="기간">
          {WINDOWS.map((y) => (
            <button key={y} type="button" aria-pressed={years === y} onClick={() => setYears(y)}>{y}년</button>
          ))}
        </div>
      }
    >
      {state === null ? (
        <CardState kind="loading">멀티플 밴드를 불러오는 중입니다…</CardState>
      ) : state.kind === 'failed' ? (
        <CardState kind="error">멀티플 밴드를 가져오지 못함{state.message === '' ? '' : ` (${state.message})`}</CardState>
      ) : state.data.status === 'unconfigured' ? (
        <CardState kind="error">DART API 키가 서버에 없어 국내 재무를 모릅니다</CardState>
      ) : !state.data.tracked ? (
        <p className="card-note">관심 종목만 재무를 받습니다. ☆로 관심 종목에 넣으면 공시 재무를 받아 밴드를 그립니다.</p>
      ) : state.data.status === 'pending' ? (
        <CardState kind="loading">공시 재무를 받는 중입니다 (국내 종목은 처음에 1분쯤 걸립니다)…</CardState>
      ) : state.data.quarters === 0 ? (
        <CardState kind="empty">공시 재무가 없습니다 (ETF·우선주·해외 상장사 등).</CardState>
      ) : state.data.date === null ? (
        <CardState kind="empty">저장된 일봉이 없어 멀티플을 계산하지 못했습니다.</CardState>
      ) : (
        <ValuationBody data={state.data} years={years} />
      )}
      {data?.tracked && data.status !== 'unconfigured' && (
        <p className="stocks-source-note">
          재무는 {VALUATION_SOURCE_NOTE[data.source]}의 최근 4분기 합(TTM)과 분기 말 잔액, 가격은 저장된 일봉 종가
          {data.priceSource === 'toss' ? '(토스)' : '(야후, 분할 반영)'} · 날마다 그날 전에 공시된 가장 최근 분기로 계산하고, 적자·자본잠식인
          날은 밴드에서 뺍니다 · PER = 주가 ÷ 희석 EPS(국내 기본 EPS), PBR = 시총 ÷ 지배주주 자본, PSR = 시총 ÷ 매출, EV/EBITDA = (시총 +
          차입금 − 현금) ÷ (영업이익 + 감가상각비) · 밴드는 그 기간 거래일 값의 10·25·50·75·90 백분위
        </p>
      )}
    </Card>
  );
}

function ValuationBody({ data, years }: { data: StockValuation; years: Window }) {
  const [selected, setSelected] = useState<ValuationMetricId>('per');
  const metric = data.metrics.find((m) => m.id === selected) ?? data.metrics[0];
  return (
    <div className="stocks-valuation-body">
      {data.status === 'failed' && (
        <p className="stocks-disclosure-stale" role="status">
          새 재무를 가져오지 못함{data.fetchedAt === null ? '' : ` · ${formatTime(Date.parse(data.fetchedAt))}에 받은 재무입니다`}.
        </p>
      )}
      <p className="stocks-sub">
        {data.date} 종가
        {data.quarter !== null && ` · ${quarterText(data.quarter.end)} 분기 재무(공시 ${data.quarter.filed})`}
      </p>
      <div className="stocks-table-wrap">
        <table className="stocks-table stocks-valuation-table" aria-label={`멀티플 ${years}년 밴드`}>
          <thead>
            <tr>
              <th scope="col">지표</th>
              <th scope="col">지금</th>
              <th scope="col">{years}년 밴드</th>
              <th scope="col">위치</th>
            </tr>
          </thead>
          <tbody>
            {data.metrics.map((m) => (
              <MetricRow key={m.id} m={m} band={bandOf(m, years)} picked={m.id === metric?.id} onPick={() => setSelected(m.id)} />
            ))}
          </tbody>
        </table>
      </div>
      {metric !== undefined && <Trend data={data} m={metric} band={bandOf(metric, years)} years={years} />}
    </div>
  );
}

function MetricRow({ m, band, picked, onPick }: { m: ValuationMetric; band: ValuationBand | null; picked: boolean; onPick: () => void }) {
  const tone = rankTone(band?.rank ?? null);
  return (
    <tr>
      <th scope="row">
        <button type="button" className="stocks-row-pick" aria-pressed={picked} onClick={onPick}>{METRIC_LABELS[m.id]}</button>
      </th>
      <td>{m.current === null ? <span className="stocks-sub">{missingText(m)}</span> : multipleText(m.current)}</td>
      <td className="stocks-valuation-bar-cell">
        {band === null ? null : <BandBar band={band} current={m.current} label={METRIC_LABELS[m.id]} />}
      </td>
      <td>
        <span className={`stocks-valuation-rank is-${tone}`}>{rankText(band?.rank ?? null)}</span>
        <span className="stocks-reaction-note">
          {band === null || band.p50 === null
            ? band !== null && band.days > 0 ? `${band.days}일치, 밴드엔 부족` : '—'
            : `중앙 ${multipleText(band.p50)}`}
        </span>
      </td>
    </tr>
  );
}

/** The 10–90 and 25–75 percentile ranges on one bar, the median and the current value. */
function BandBar({ band, current, label }: { band: ValuationBand; current: number | null; label: string }) {
  const range = barRange(band, current);
  if (range === null || band.p25 === null || band.p50 === null || band.p75 === null || band.p10 === null || band.p90 === null) {
    return null;
  }
  const at = (v: number) => `${((v - range.lo) / (range.hi - range.lo)) * 100}%`;
  const width = (a: number, b: number) => `${((b - a) / (range.hi - range.lo)) * 100}%`;
  const text = `${label} 10~90% ${multipleText(band.p10)}~${multipleText(band.p90)}, 25~75% ${multipleText(band.p25)}~${multipleText(band.p75)}, 중앙 ${multipleText(band.p50)}${current === null ? '' : `, 지금 ${multipleText(current)}`}`;
  return (
    <div
      className="stocks-valuation-bar"
      role="img"
      aria-label={text}
      title={text}
    >
      <span className="stocks-valuation-band is-outer" style={{ left: at(band.p10), width: width(band.p10, band.p90) }} />
      <span className="stocks-valuation-band is-inner" style={{ left: at(band.p25), width: width(band.p25, band.p75) }} />
      <span className="stocks-valuation-median" style={{ left: at(band.p50) }} />
      {current !== null && <span className="stocks-valuation-now" style={{ left: at(current) }} />}
    </div>
  );
}

const CHART_W = 320;
const CHART_H = 110;

/** The picked multiple month by month over the window, over its 10–90 and 25–75 percentile ranges. */
function Trend({ data, m, band, years }: { data: StockValuation; m: ValuationMetric; band: ValuationBand | null; years: Window }) {
  const points = windowSeries(data, m.id, years);
  const first = points[0];
  const last = points.at(-1);
  if (first === undefined || last === undefined || points.length < 2) {
    return <p className="stocks-sub">{METRIC_LABELS[m.id]} 추이를 그릴 만큼 값이 쌓이지 않았습니다.</p>;
  }
  const levels = band === null ? [] : [band.p10, band.p25, band.p50, band.p75, band.p90].filter((v): v is number => v !== null);
  const values = points.map((p) => p.value);
  const lo = Math.min(...values, ...levels);
  const hi = Math.max(...values, ...levels);
  const span = hi - lo || 1;
  const t0 = Date.parse(first.date);
  const t1 = Date.parse(last.date);
  const x = (date: string) => ((Date.parse(date) - t0) / (t1 - t0 || 1)) * CHART_W;
  const y = (v: number) => CHART_H - ((v - lo) / span) * CHART_H;
  const rect = (a: number | null, b: number | null, cls: string) =>
    a === null || b === null ? null : <rect className={cls} x={0} width={CHART_W} y={y(b)} height={Math.max(0, y(a) - y(b))} />;
  return (
    <figure className="stocks-valuation-trend">
      <svg viewBox={`0 0 ${CHART_W} ${CHART_H}`} preserveAspectRatio="none" role="img"
        aria-label={`${first.date}부터 ${last.date}까지 ${METRIC_LABELS[m.id]} 월말 추이, ${multipleText(lo)}~${multipleText(hi)}`}>
        {band !== null && rect(band.p10, band.p90, 'is-outer')}
        {band !== null && rect(band.p25, band.p75, 'is-inner')}
        {band?.p50 != null && (
          <line className="is-median" x1={0} x2={CHART_W} y1={y(band.p50)} y2={y(band.p50)} vectorEffect="non-scaling-stroke" />
        )}
        {trendSegments(points).map(([head, ...rest]) =>
          rest.length === 0 ? (
            <circle key={head.date} className="is-dot" cx={x(head.date)} cy={y(head.value)} r={1.5} />
          ) : (
            <polyline key={head.date} className="is-line" vectorEffect="non-scaling-stroke"
              points={[head, ...rest].map((p) => `${x(p.date).toFixed(1)},${y(p.value).toFixed(1)}`).join(' ')} />
          ))}
      </svg>
      <figcaption className="stocks-sub">
        {METRIC_LABELS[m.id]} 월말 값 {first.date.slice(0, 7)}~{last.date.slice(0, 7)} · 세로 {multipleText(lo)}~{multipleText(hi)} ·
        진한 띠 25~75%, 옅은 띠 10~90%, 점선 중앙값 · 끊긴 곳은 적자·자료 없음
        {band !== null && band.from !== null && band.from > `${Number(last.date.slice(0, 4)) - years}${last.date.slice(4)}` &&
          ` · 값은 ${band.from}부터`}
      </figcaption>
    </figure>
  );
}
