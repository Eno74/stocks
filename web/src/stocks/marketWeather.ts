import type { MarketSignalId, MarketWeather, MarketWeatherKind, MarketWeatherSignal } from '../lib/model.ts';

/** Display names; the threshold values come from the server. */
export const SIGNAL_LABEL: Readonly<Record<MarketSignalId, string>> = {
  curve: '장단기 금리차 (10년−2년)',
  highYield: '하이일드 스프레드',
  vix: 'VIX',
  us10y: '미국 10년물',
};

/** Short names for the one-line strip. */
export const SIGNAL_SHORT: Readonly<Record<MarketSignalId, string>> = {
  curve: '금리차',
  highYield: '하이일드',
  vix: 'VIX',
  us10y: '10년물',
};

export const WEATHER_TEXT: Readonly<Record<MarketWeatherKind, { label: string; icon: string }>> = {
  clear: { label: '맑음', icon: '☀️' },
  'partly-cloudy': { label: '구름 조금', icon: '⛅' },
  rain: { label: '비', icon: '🌧️' },
};

const TWO = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 2, maximumFractionDigits: 2 });
const SIGNED = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 2, maximumFractionDigits: 2, signDisplay: 'exceptZero' });

/** "0.29%p", "3.52%", "28.44"; "—" without a value. VIX is index points, the curve a yield difference. */
export function formatSignalValue(id: MarketSignalId, value: number | null): string {
  if (value === null) return '—';
  if (id === 'vix') return TWO.format(value);
  return id === 'curve' ? `${SIGNED.format(value)}%p` : `${TWO.format(value)}%`;
}

/** "+0.12%p", "−1.30"; percent series change in percentage points. */
export function formatSignalChange(id: MarketSignalId, change: number | null): string {
  if (change === null) return '—';
  return id === 'vix' ? SIGNED.format(change) : `${SIGNED.format(change)}%p`;
}

/** The rule that makes a signal a risk, from its server threshold. */
export function signalRule(signal: Pick<MarketWeatherSignal, 'id' | 'threshold'>): string {
  const t = signal.threshold;
  switch (signal.id) {
    case 'curve':
      return `${TWO.format(t)}%p 미만(역전)이면 위험`;
    case 'highYield':
      return `${TWO.format(t)}% 초과면 위험`;
    case 'vix':
      return `${TWO.format(t)} 초과면 위험`;
    case 'us10y':
      return `1개월 +${TWO.format(t)}%p 이상 오르면 위험`;
  }
}

/** "11. 20." from a FRED date. */
export function formatSignalDate(date: string): string {
  const [, m, d] = date.split('-');
  return m === undefined || d === undefined ? date : `${Number(m)}. ${Number(d)}.`;
}

/** Why there is no weather verdict, or null when there is one or the cache is still empty. */
export function weatherNote(weather: MarketWeather): string | null {
  if (weather.status === 'unconfigured') return '설정 필요 (서버 FRED_API_KEY)';
  if (weather.status === 'pending') return 'FRED 자료를 아직 받지 못했습니다. 서버가 곧 받아 옵니다.';
  if (weather.status === 'failed') return 'FRED에서 일부 지표를 가져오지 못해 마지막으로 받은 값을 표시합니다.';
  if (weather.weather === null) return '지표가 모두 모이지 않아 날씨를 판단하지 않았습니다.';
  return null;
}

export function signalOf(weather: MarketWeather | null, id: MarketSignalId): MarketWeatherSignal | undefined {
  return weather?.signals.find((s) => s.id === id);
}
