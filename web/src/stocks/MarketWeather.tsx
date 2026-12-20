import { useEffect, useState } from 'react';
import { getUsdKrwHistory } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import type { RatePoint } from '../lib/model.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus } from '../ui/CacheStatus.tsx';
import { Card } from '../ui/Card.tsx';
import { getStockFx } from './api.ts';
import { marketSession, marketSessionText } from './marketSchedule.ts';
import {
  formatSignalDate,
  SIGNAL_LABEL,
  SIGNAL_SHORT,
  signalFigure,
  signalOf,
  signalRule,
  WEATHER_TEXT,
  weatherNote,
} from './marketWeather.ts';
import type { MarketPoint, MarketSignalId, MarketWeather, MarketWeatherKind } from './model.ts';
import { sparklinePoints, toneOf } from './stocks.ts';

/** Every risk signal the verdict counts, the 10-year yield included, in list order. */
const HOME_SIGNALS: readonly MarketSignalId[] = ['us10y', 'curve', 'highYield', 'vix'];
const VERDICT_RULE = '위험 신호 0개 맑음 · 1개 구름 조금 · 2개 이상 비 (미국 10년물 포함)';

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

/** The verdict's sky, drawn in the page's ink with amber for the sun and blue for rain. */
function SkyIcon({ kind }: { kind: MarketWeatherKind }) {
  const sun = <circle cx="9" cy="8" r="5" fill="none" stroke="var(--note)" strokeWidth="1.6" />;
  const cloud = <path d="M10 18h12a4 4 0 0 0 0-8 6 6 0 0 0-11.3 1.5A3.4 3.4 0 0 0 10 18z" fill="var(--paper)" stroke="var(--ink2)" strokeWidth="1.6" />;
  return (
    <svg className="weather-sky-icon" viewBox="0 0 28 24" aria-hidden="true">
      {kind === 'clear' && (
        <>
          <circle cx="14" cy="11" r="5" fill="none" stroke="var(--note)" strokeWidth="1.6" />
          <path d="M14 1.5v3M14 17.5v3M4.5 11h3M20.5 11h3M7.3 4.3l2 2M18.7 15.7l2 2M7.3 17.7l2-2M18.7 6.3l2-2" stroke="var(--note)" strokeWidth="1.4" />
        </>
      )}
      {kind === 'partly-cloudy' && <>{sun}{cloud}</>}
      {kind === 'rain' && (
        <>
          {cloud}
          <path d="M12 20.5l-1 2.5M16.5 20.5l-1 2.5M21 20.5l-1 2.5" stroke="var(--dn)" strokeWidth="1.4" />
        </>
      )}
    </svg>
  );
}

/** Both regular sessions in one line of Seoul time, re-read every minute. */
function Sessions() {
  const [now, setNow] = useState(() => new Date());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(new Date()), 60_000);
    return () => window.clearInterval(timer);
  }, []);
  return (
    <p className="weather-sessions">
      국내 {marketSessionText(marketSession('KR', now), now)}, 미국 {marketSessionText(marketSession('US', now), now)}
    </p>
  );
}

/**
 * 시장 날씨 beside the morning summary: the verdict with its sky, how many of the four risk signals are on,
 * and one line per signal with the figure it is judged on and 위험 (amber) or 정상. 기준 adds each signal's
 * rule and date. The indices live in the market strip above.
 */
export function MarketWeatherPanel() {
  const cached = useCached(caches.stocksWeather);
  const [details, setDetails] = useState(false);
  const weather = cached.data;
  const kind = weather?.weather ?? null;
  const note = weather === null ? null : weatherNote(weather);
  const signals = HOME_SIGNALS.map((id) => ({ id, signal: signalOf(weather, id) }));
  const stored = signals.some(({ signal }) => signal?.value != null);
  const dates = signals.flatMap(({ signal }) => (signal?.date == null ? [] : [signal.date])).sort();
  const asOf = dates.at(-1);

  return (
    <Card
      title="시장 날씨"
      className="stocks-weather"
      bodyClassName="weather-body"
      meta={asOf === undefined ? undefined : <span className="stocks-sub">FRED {formatSignalDate(asOf)} 기준</span>}
      summary={weather === null || kind === null ? undefined : `${WEATHER_TEXT[kind]} · 위험 ${weather.risks}/${weather.signals.length}`}
    >
      {weather !== null && kind !== null && (
        <div className="weather-verdict" title={VERDICT_RULE}>
          <p className="weather-sky"><SkyIcon kind={kind} />{WEATHER_TEXT[kind]}</p>
          <p className="weather-why">위험 신호 {weather.signals.length}개 중 {weather.risks === 0 ? '켜진 것이 없습니다' : `${weather.risks}개가 켜졌습니다`}.</p>
        </div>
      )}
      {weather === null && cached.error === null && <p className="card-note">아직 자료를 가져오지 않았습니다.</p>}
      {stored && (
        <ul className="weather-signals" aria-label="위험 신호">
          {signals.map(({ id, signal }) => (
            <li key={id} className={signal?.risk ? 'weather-signal is-risk' : 'weather-signal'} title={signal === undefined ? undefined : `${SIGNAL_LABEL[id]} · ${signalRule(signal)}`}>
              <span className="weather-signal-name">
                {SIGNAL_SHORT[id]} <span className="num">{signal === undefined ? '—' : signalFigure(signal)}</span>
              </span>
              <span className="weather-signal-state">{signal?.risk == null ? '—' : signal.risk ? '위험' : '정상'}</span>
              {details && signal !== undefined && (
                <span className="weather-signal-rule">
                  {signalRule(signal)}{signal.date !== null && ` · ${formatSignalDate(signal.date)} 기준`}
                </span>
              )}
            </li>
          ))}
        </ul>
      )}
      {note !== null && <p className="card-note">{note}</p>}
      <CacheStatus cached={cached} label="시장 날씨" />
      <Sessions />
      {stored && (
        <button type="button" className="weather-more" aria-expanded={details} onClick={() => setDetails((now) => !now)}>
          {details ? '기준 닫기' : '판단 기준'}
        </button>
      )}
      {details && <p className="weather-sessions">{VERDICT_RULE}</p>}
    </Card>
  );
}
