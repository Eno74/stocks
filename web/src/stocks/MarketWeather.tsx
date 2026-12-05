import { caches } from '../lib/cache.ts';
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
import type { MarketPoint, MarketSignalId, MarketWeatherSignal } from './model.ts';
import { sparklinePoints, toneOf } from './stocks.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus, formatTime } from '../ui/CacheStatus.tsx';
import { Card } from '../ui/Card.tsx';
import { SignedChange } from './SignedChange.tsx';

/** Every risk signal the verdict counts gets a home weather card, the 10-year yield included. */
const HOME_SIGNALS: readonly MarketSignalId[] = ['curve', 'highYield', 'vix', 'us10y'];
const EMPTY = '아직 자료를 가져오지 않았습니다.';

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

/** Home: the weather verdict and one card per risk signal. */
export function MarketWeatherPanel() {
  const cached = useCached(caches.stocksWeather);
  const weather = cached.data;
  const kind = weather?.weather ?? null;
  const note = weather === null ? null : weatherNote(weather);
  return (
    <Card
      title="시장 날씨"
      className="stocks-weather"
      bodyClassName="stocks-weather-body"
      meta={weather?.updatedAt == null ? undefined : <span className="stocks-sub">FRED {formatTime(Date.parse(weather.updatedAt))} 수집</span>}
    >
      <div className="stocks-weather-title">
        {weather !== null && kind !== null && (
          <p className={`stocks-weather-verdict is-${kind}`}>
            <span className="stocks-weather-icon" aria-hidden="true">{WEATHER_TEXT[kind].icon}</span>
            <strong>{WEATHER_TEXT[kind].label}</strong>
            <span className="stocks-sub">위험 신호 {weather.risks}/{weather.signals.length}</span>
          </p>
        )}
        {weather === null && cached.error === null && <p className="card-note">{EMPTY}</p>}
        {note !== null && <p className="card-note">{note}</p>}
        <span className="stocks-sub">위험 신호 0개 맑음 · 1개 구름 조금 · 2개 이상 비 (미국 10년물 포함)</span>
        <CacheStatus cached={cached} label="시장 날씨" />
      </div>
      <ul className="stocks-weather-cards">
        {HOME_SIGNALS.map((id) => <SignalCard key={id} id={id} signal={signalOf(weather, id)} />)}
      </ul>
    </Card>
  );
}

/** Home index strip: the US 10-year yield, its change since the previous day and its one-month rise signal. */
export function Us10yCard() {
  const weather = useCached(caches.stocksWeather).data;
  const signal = signalOf(weather, 'us10y');
  const history = signal?.history ?? [];
  const previous = history[history.length - 2];
  return (
    <li className={`card card-tile stocks-index-card${signal?.risk ? ' is-risk' : ''}`}>
      <span className="stocks-index-name">미국 10년물</span>
      {signal === undefined || signal.value === null || signal.date === null ? (
        <span className="card-note">
          {weather === null ? EMPTY : weather.status === 'unconfigured' ? '설정 필요 (서버 FRED_API_KEY)' : '자료 없음'}
        </span>
      ) : (
        <>
          <strong className="stocks-index-value">{formatSignalValue('us10y', signal.value)}</strong>
          <SignedChange change={previous === undefined ? null : signal.value - previous.value} rate={null}
            format={(abs) => `${abs.toFixed(2)}%p`} />
          <Sparkline points={history} what="미국 10년물 금리" />
          <span className="stocks-sub">
            1개월 {formatSignalChange('us10y', signal.change)}
            {signal.risk && ' · 급등'} · FRED {formatSignalDate(signal.date)}
          </span>
        </>
      )}
    </li>
  );
}

/** Stock tab: the verdict and the four values in one line; a risky value is highlighted. */
export function MarketWeatherStrip() {
  const cached = useCached(caches.stocksWeather);
  const weather = cached.data;
  const kind = weather?.weather ?? null;
  return (
    <section className="card stocks-weather-strip" aria-label="시장 날씨">
      <strong>시장 날씨</strong>
      {weather !== null && kind !== null ? (
        <span className={`stocks-weather-badge is-${kind}`}>
          <span aria-hidden="true">{WEATHER_TEXT[kind].icon}</span> {WEATHER_TEXT[kind].label} · 위험 {weather.risks}/{weather.signals.length}
        </span>
      ) : (
        <span className="stocks-sub">{weather === null ? (cached.error === null ? EMPTY : '') : weatherNote(weather)}</span>
      )}
      {weather?.signals.map((s) => s.value !== null && (
        <span key={s.id} className={`stocks-weather-item${s.risk ? ' is-risk' : ''}`} title={signalRule(s)}>
          {SIGNAL_SHORT[s.id]} {formatSignalValue(s.id, s.value)}
          {s.id === 'us10y' && ` (1개월 ${formatSignalChange(s.id, s.change)})`}
        </span>
      ))}
      <CacheStatus cached={cached} label="시장 날씨" />
    </section>
  );
}
