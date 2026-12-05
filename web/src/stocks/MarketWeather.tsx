import { useEffect, useState } from 'react';
import { getUsdKrwHistory } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import { formatEconomyPeriod } from '../lib/economy.ts';
import type { EconomyIndicator, RatePoint } from '../lib/model.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus, formatTime } from '../ui/CacheStatus.tsx';
import { Card } from '../ui/Card.tsx';
import { getStockFx } from './api.ts';
import { regularSessionOpen } from './marketSchedule.ts';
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
import type { MarketIndex, MarketIndexCode, MarketPoint, MarketSignalId, MarketWeather, MarketWeatherSignal } from './model.ts';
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

/** The indices of the weather card's first line; the Dow waits in the details. */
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

/** The live Toss won-dollar rate, read again on every market refresh tick; null until known or without Toss. */
function useLiveUsdKrw(): number | null {
  const tick = useCached(caches.stocksIndices).fetchedAt;
  const [rate, setRate] = useState<number | null>(null);
  useEffect(() => {
    void tick;
    let current = true;
    // A failed read keeps the last rate; until one is known the card shows the ECOS close.
    getStockFx().then((fx) => { if (current) setRate(fx.usdKrw); }, () => {});
    return () => { current = false; };
  }, [tick]);
  return rate;
}

/** ECOS won-dollar closes of about three months for the details' line, read once the details open (ECOS updates daily). */
function useUsdKrwHistory(): { points: readonly RatePoint[]; failed: boolean } {
  const [state, setState] = useState<{ points: readonly RatePoint[]; failed: boolean }>({ points: [], failed: false });
  useEffect(() => {
    let current = true;
    getUsdKrwHistory().then(
      (points) => { if (current) setState({ points, failed: false }); },
      () => { if (current) setState((now) => ({ points: now.points, failed: true })); },
    );
    return () => { current = false; };
  }, []);
  return state;
}

/** VIX and its change since the previous FRED day. */
function vixOf(weather: MarketWeather | null): { value: number; change: number | null } | null {
  const signal = signalOf(weather, 'vix');
  if (signal === undefined || signal.value === null) return null;
  const previous = signal.history.at(-2);
  return { value: signal.value, change: previous === undefined ? null : signal.value - previous.value };
}

/**
 * Home: 시장 날씨. The first line holds the major indices, the won-dollar rate and VIX, with the verdict
 * and one chip per risk signal at its end; 자세히 opens the index tiles with their three-month lines (the
 * Dow, the ECOS won-dollar line and the US 10-year yield there too) and the signal cards with their rules.
 */
export function MarketWeatherPanel({ closingRate }: { closingRate: EconomyIndicator | undefined }) {
  const cached = useCached(caches.stocksWeather);
  const indices = useCached(caches.stocksIndices);
  const liveRate = useLiveUsdKrw();
  const [details, setDetails] = useState(false);
  const weather = cached.data;
  const kind = weather?.weather ?? null;
  const note = weather === null ? null : weatherNote(weather);
  const byCode = new Map((indices.data ?? []).map((index) => [index.code, index] as const));
  const rate = liveRate ?? (closingRate?.value != null ? closingRate.value : null);
  const vix = vixOf(weather);
  const kospi = byCode.get('KOSPI');
  const asOf = indices.fetchedAt === null ? null : formatTime(indices.fetchedAt);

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
      <div className="stocks-weather-row">
        <ul className="stocks-weather-strip" aria-label="주요 지수·환율·VIX">
          {STRIP_INDICES.map((code) => (
            <StripIndex key={code} label={INDEX_ORDER.find((i) => i.code === code)?.label ?? code} index={byCode.get(code)} />
          ))}
          <li>
            <span className="stocks-sub">원/달러</span>
            <strong>{rate === null ? '—' : RATE_KRW.format(rate)}</strong>
            {liveRate === null && rate !== null && <span className="stocks-sub">ECOS 종가</span>}
          </li>
          <li>
            <span className="stocks-sub">VIX</span>
            <strong>{vix === null ? '—' : formatSignalValue('vix', vix.value)}</strong>
            {vix !== null && <SignedChange change={vix.change} rate={null} format={(abs) => abs.toFixed(2)} />}
          </li>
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
      </div>
      {weather === null && cached.error === null && <p className="card-note">{EMPTY}</p>}
      {note !== null && <p className="card-note">{note}</p>}
      <CacheStatus cached={cached} label="시장 날씨" />
      <CacheStatus cached={indices} label="지수" />
      {details && (
        <>
          <IndexTiles indices={indices.data} liveRate={liveRate} closingRate={closingRate} />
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

function StripIndex({ label, index }: { label: string; index: MarketIndex | undefined }) {
  return (
    <li>
      <span className="stocks-sub">{label}</span>
      <strong>{index?.value == null ? '—' : formatIndex(index.value)}</strong>
      {index !== undefined && index.error === null && <SignedChange change={null} rate={index.changeRate} />}
    </li>
  );
}

/** The details' index tiles with three-month sparklines, the won-dollar rate with its ECOS line and the US 10-year yield. */
function IndexTiles({ indices, liveRate, closingRate }: {
  indices: readonly MarketIndex[] | null;
  liveRate: number | null;
  closingRate: EconomyIndicator | undefined;
}) {
  const fx = useUsdKrwHistory();
  const byCode = new Map((indices ?? []).map((index) => [index.code, index] as const));
  return (
    <ul className="stocks-index-cards" aria-label="지수·환율·금리 추이">
      {INDEX_ORDER.map(({ code, label }) => {
        const index = byCode.get(code);
        return (
          <li key={code} className="card card-tile stocks-index-card">
            <span className="stocks-index-name">{label}</span>
            {index === undefined ? (
              <span className="card-note">{indices === null ? EMPTY : '자료 없음'}</span>
            ) : index.error !== null ? (
              <span className="card-note">{INDEX_ERROR[index.error]}</span>
            ) : (
              <>
                <strong className="stocks-index-value">{index.value === null ? '—' : formatIndex(index.value)}</strong>
                <SignedChange change={index.change} rate={index.changeRate} format={formatIndex} />
                <Sparkline points={index.history.map(({ date, close }) => ({ date, value: close }))} what="종가" />
                {index.at !== null && <span className="stocks-sub">{formatTime(Date.parse(index.at))}</span>}
              </>
            )}
          </li>
        );
      })}
      <li className="card card-tile stocks-index-card">
        <span className="stocks-index-name">원/달러</span>
        {liveRate !== null ? (
          <strong className="stocks-index-value">{RATE_KRW.format(liveRate)}</strong>
        ) : closingRate?.value != null ? (
          <>
            <strong className="stocks-index-value">{RATE_KRW.format(closingRate.value)}</strong>
            <span className="stocks-sub">ECOS 종가 · {formatEconomyPeriod(closingRate.period)}</span>
          </>
        ) : <span className="card-note">환율 없음</span>}
        <Sparkline points={fx.points} what="원/달러 환율 종가" />
        {fx.points.length > 1 ? (
          <span className="stocks-sub">최근 3개월</span>
        ) : fx.failed && <span className="stocks-sub">환율 추이를 가져오지 못했습니다</span>}
      </li>
      <Us10yTile />
    </ul>
  );
}

/** The US 10-year yield, its change since the previous day and its one-month rise signal. */
function Us10yTile() {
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
