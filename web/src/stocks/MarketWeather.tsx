import { useEffect, useState } from 'react';
import { getUsdKrwHistory } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import type { RatePoint } from '../lib/model.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus, formatTime } from '../ui/CacheStatus.tsx';
import { Card } from '../ui/Card.tsx';
import { getStockFx } from './api.ts';
import { marketSession, marketSessionText, regularSessionOpen } from './marketSchedule.ts';
import {
  formatSignalChange,
  formatSignalDate,
  formatSignalValue,
  SIGNAL_LABEL,
  SIGNAL_SHORT,
  signalOf,
  signalRule,
  WEATHER_TEXT,
  weatherNote,
} from './marketWeather.ts';
import type { MarketIndexCode, MarketPoint, MarketSignalId, MarketWeather, MarketWeatherSignal } from './model.ts';
import { SignedChange } from './SignedChange.tsx';
import { formatIndex, formatRate, sparklinePoints, toneOf } from './stocks.ts';

/** Every risk signal the verdict counts, the 10-year yield included. */
const HOME_SIGNALS: readonly MarketSignalId[] = ['curve', 'highYield', 'vix', 'us10y'];
const EMPTY = '아직 자료를 가져오지 않았습니다.';

const INDEX_ORDER: readonly { code: MarketIndexCode; label: string }[] = [
  { code: 'KOSPI', label: '코스피' },
  { code: 'KOSDAQ', label: '코스닥' },
  { code: 'SPX', label: 'S&P 500' },
  { code: 'COMP', label: '나스닥' },
  { code: 'DJI', label: '다우존스' },
];

/** The indices of the weather list; the Dow waits in the details. */
const STRIP_INDICES: readonly MarketIndexCode[] = ['KOSPI', 'KOSDAQ', 'SPX', 'COMP'];

const INDEX_ERROR = {
  'not-configured': '증권사 Open API가 설정되지 않았습니다.',
  upstream: '가져오지 못했습니다.',
} as const;

const RATE_KRW = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 2, maximumFractionDigits: 2 });

/** A line over the points, coloured by the change over the span. */
export function Sparkline({ points, what }: { points: readonly MarketPoint[]; what: string }) {
  const first = points[0];
  const last = points[points.length - 1];
  if (first === undefined || last === undefined || points.length < 2) return null;
  return (
    <svg className={`stocks-index-spark stock-${toneOf(last.value - first.value)}`} viewBox="0 0 100 32"
      preserveAspectRatio="none" role="img" aria-label={`${first.date}부터 ${last.date}까지 ${what} 추이`}>
      <polyline points={sparklinePoints(points.map((p) => p.value), 100, 32)} vectorEffect="non-scaling-stroke" />
    </svg>
  );
}

function RiskChip({ risk }: { risk: boolean | null }) {
  if (risk === null) return null;
  return <span className={`stocks-weather-chip${risk ? ' is-risk' : ''}`}>{risk ? '위험' : '정상'}</span>;
}

function SignalCard({ id, signal }: { id: MarketSignalId; signal: MarketWeatherSignal | undefined }) {
  return (
    <li className={signal?.risk ? 'is-risk' : undefined}>
      <span className="stocks-weather-name">
        {SIGNAL_LABEL[id]}
        {signal !== undefined && <RiskChip risk={signal.risk} />}
      </span>
      {signal === undefined || signal.value === null || signal.date === null ? (
        <span className="card-note">자료 없음</span>
      ) : (
        <>
          <strong className="stocks-weather-value">{formatSignalValue(id, signal.value)}</strong>
          <span className="stocks-sub">1개월 {formatSignalChange(id, signal.change)} · {formatSignalDate(signal.date)} 기준</span>
          <Sparkline points={signal.history} what={SIGNAL_LABEL[id]} />
        </>
      )}
      {signal !== undefined && <span className="stocks-sub">{signalRule(signal)}</span>}
    </li>
  );
}

/** The read of the live rate for one market refresh tick, shared by the bar and the weather card. */
let fxRead: { tick: number | null; rate: Promise<number | null> } | null = null;

/** The live Toss won-dollar rate, read again on every market refresh tick; null until known or without Toss. */
function useLiveUsdKrw(): number | null {
  const tick = useCached(caches.stocksIndices).fetchedAt;
  const [rate, setRate] = useState<number | null>(null);
  useEffect(() => {
    let current = true;
    if (fxRead?.tick !== tick) fxRead = { tick, rate: getStockFx().then((fx) => fx.usdKrw) };
    // A failed read keeps the last rate; until one is known the ECOS close stands in.
    fxRead.rate.then((usdKrw) => { if (current) setRate(usdKrw); }, () => {});
    return () => { current = false; };
  }, [tick]);
  return rate;
}

/** ECOS won-dollar closes of about three months, read once per page load (ECOS updates daily). */
let usdKrwHistory: Promise<RatePoint[]> | null = null;

function useUsdKrwHistory(): { points: readonly RatePoint[]; failed: boolean } {
  const [state, setState] = useState<{ points: readonly RatePoint[]; failed: boolean }>({ points: [], failed: false });
  useEffect(() => {
    let current = true;
    usdKrwHistory ??= getUsdKrwHistory();
    usdKrwHistory.then(
      (points) => { if (current) setState({ points, failed: false }); },
      () => {
        usdKrwHistory = null;
        if (current) setState((now) => ({ points: now.points, failed: true }));
      },
    );
    return () => { current = false; };
  }, []);
  return state;
}

/**
 * The won-dollar rate: the live Toss rate, else the latest ECOS close (`live` false); `changeRate` is
 * against the latest ECOS close for a live rate, against the close before it otherwise. `points` are the
 * ECOS closes with a live rate as the last point.
 */
export function useUsdKrw(): { rate: number | null; live: boolean; changeRate: number | null; points: readonly MarketPoint[]; failed: boolean } {
  const live = useLiveUsdKrw();
  const history = useUsdKrwHistory();
  const closes = history.points;
  const last = closes[closes.length - 1];
  const base = live !== null ? last : closes[closes.length - 2];
  const rate = live ?? last?.value ?? null;
  const changeRate = rate === null || base === undefined || base.value === 0 ? null : (rate / base.value - 1) * 100;
  const points = live === null ? closes : [...closes, { date: '지금', value: live }];
  return { rate, live: live !== null, changeRate, points, failed: history.failed };
}

/** VIX and its change since the previous FRED day. */
export function vixOf(weather: MarketWeather | null): { value: number; changeRate: number | null; history: readonly MarketPoint[] } | null {
  const signal = signalOf(weather, 'vix');
  if (signal === undefined || signal.value === null) return null;
  const previous = signal.history.at(-2);
  const changeRate = previous === undefined || previous.value === 0 ? null : (signal.value / previous.value - 1) * 100;
  return { value: signal.value, changeRate, history: signal.history };
}

/** One line of the weather list: name, three-month line, value and change. */
function WeatherRow({ label, value, changeRate, points, note }: {
  label: string;
  value: string;
  changeRate: number | null;
  points: readonly MarketPoint[];
  note?: string;
}) {
  return (
    <li className="stocks-weather-row">
      <span className="stocks-weather-name">{label}</span>
      <Sparkline points={points} what={label} />
      <span className="stocks-weather-figure">
        <strong className="stocks-weather-number">{value}</strong>
        {note !== undefined ? <span className="stocks-sub">{note}</span> : <SignedChange change={null} rate={changeRate} />}
      </span>
    </li>
  );
}

const SESSIONS: readonly { market: 'KR' | 'US'; label: string }[] = [
  { market: 'KR', label: '국내 정규장' },
  { market: 'US', label: '미국 정규장' },
];

/** The two regular sessions in Seoul time, re-read every minute. */
function Sessions() {
  const [now, setNow] = useState(() => new Date());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(new Date()), 60_000);
    return () => window.clearInterval(timer);
  }, []);
  return (
    <dl className="stocks-sessions" aria-label="장 일정">
      {SESSIONS.map(({ market, label }) => {
        const session = marketSession(market, now);
        return (
          <div key={market}>
            <dt>{label}</dt>
            <dd className={session.open ? 'is-open' : undefined}>{marketSessionText(session, now)}</dd>
          </div>
        );
      })}
    </dl>
  );
}

/**
 * 시장 날씨 for the home's right column: the major indices, the won-dollar rate and VIX one per line with
 * their three-month lines, the verdict and one chip per risk signal, and both regular sessions. 자세히 adds
 * the Dow and the US 10-year yield and the signal cards with their rules.
 */
export function MarketWeatherPanel() {
  const cached = useCached(caches.stocksWeather);
  const indices = useCached(caches.stocksIndices);
  const fx = useUsdKrw();
  const [details, setDetails] = useState(false);
  const weather = cached.data;
  const kind = weather?.weather ?? null;
  const note = weather === null ? null : weatherNote(weather);
  const byCode = new Map((indices.data ?? []).map((index) => [index.code, index] as const));
  const vix = vixOf(weather);
  const kospi = byCode.get('KOSPI');
  const asOf = indices.fetchedAt === null ? null : formatTime(indices.fetchedAt);
  const indexRow = (code: MarketIndexCode) => {
    const index = byCode.get(code);
    const label = INDEX_ORDER.find((i) => i.code === code)?.label ?? code;
    const failed = index?.error != null ? INDEX_ERROR[index.error] : undefined;
    return (
      <WeatherRow key={code} label={label} value={index?.value == null ? '—' : formatIndex(index.value)}
        changeRate={index?.changeRate ?? null} points={(index?.history ?? []).map(({ date, close }) => ({ date, value: close }))}
        note={failed} />
    );
  };
  const us10y = signalOf(weather, 'us10y');

  return (
    <Card
      title="시장 날씨"
      className="stocks-weather"
      bodyClassName="stocks-weather-body"
      meta={
        <span className="stocks-sub">
          {regularSessionOpen(new Date()) ? '정규장' : '장 마감'}
          {asOf !== null && ` · ${asOf} 기준`}
        </span>
      }
      summary={[
        kind === null ? null : WEATHER_TEXT[kind].label,
        kospi?.changeRate == null ? null : `코스피 ${formatRate(kospi.changeRate)}`,
      ].filter((part) => part !== null).join(' · ') || undefined}
    >
      <ul className="stocks-weather-list" aria-label="주요 지수·환율·VIX">
        {STRIP_INDICES.map(indexRow)}
        <WeatherRow label="원/달러" value={fx.rate === null ? '—' : RATE_KRW.format(fx.rate)} changeRate={fx.changeRate} points={fx.points}
          note={fx.rate !== null && !fx.live ? 'ECOS 종가' : undefined} />
        <WeatherRow label="VIX" value={vix === null ? '—' : formatSignalValue('vix', vix.value)} changeRate={vix?.changeRate ?? null}
          points={vix?.history ?? []} />
        {details && indexRow('DJI')}
        {details && (
          <WeatherRow label="미국 10년물" value={us10y?.value == null ? '—' : formatSignalValue('us10y', us10y.value)} changeRate={null}
            points={us10y?.history ?? []} note={us10y?.value == null ? undefined : `1개월 ${formatSignalChange('us10y', us10y.change)}`} />
        )}
      </ul>
      <div className="stocks-weather-chips">
        {weather !== null && kind !== null && (
          <span className={`stocks-weather-verdict is-${kind}`} title="위험 신호 0개 맑음 · 1개 구름 조금 · 2개 이상 비 (미국 10년물 포함)">
            <span aria-hidden="true">{WEATHER_TEXT[kind].icon}</span> {WEATHER_TEXT[kind].label}
            <span className="stocks-sub">위험 {weather.risks}/{weather.signals.length}</span>
          </span>
        )}
        {HOME_SIGNALS.map((id) => {
          const signal = signalOf(weather, id);
          if (signal === undefined || signal.risk === null) return null;
          return (
            <span key={id} className={`stocks-weather-chip${signal.risk ? ' is-risk' : ''}`} title={signalRule(signal)}>
              {SIGNAL_SHORT[id]} {signal.risk ? '주의' : '정상'}
            </span>
          );
        })}
        <button type="button" className="stocks-weather-more" aria-expanded={details} onClick={() => setDetails((now) => !now)}>
          {details ? '접기' : '자세히'}
        </button>
      </div>
      <Sessions />
      {weather === null && cached.error === null && <p className="card-note">{EMPTY}</p>}
      {note !== null && <p className="card-note">{note}</p>}
      {fx.failed && fx.rate === null && <p className="card-note">환율을 가져오지 못했습니다.</p>}
      <CacheStatus cached={cached} label="시장 날씨" />
      <CacheStatus cached={indices} label="지수" />
      {details && (
        <>
          <ul className="stocks-weather-cards">
            {HOME_SIGNALS.map((id) => <SignalCard key={id} id={id} signal={signalOf(weather, id)} />)}
          </ul>
          <span className="stocks-sub">
            위험 신호 0개 맑음 · 1개 구름 조금 · 2개 이상 비 (미국 10년물 포함)
            {weather?.updatedAt != null && ` · FRED ${formatTime(Date.parse(weather.updatedAt))} 수집`}
          </span>
        </>
      )}
    </Card>
  );
}
