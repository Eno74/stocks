import type { MarketSignalId, MarketWeather, MarketWeatherKind, MarketWeatherSignal } from './model.ts';
import { formatSigned, MISSING } from '../lib/format.ts';

/** Display names; the threshold values come from the server. */
export const SIGNAL_LABEL: Readonly<Record<MarketSignalId, string>> = {
  curve: '장단기 금리차 (10년−2년)',
  highYield: '하이일드 스프레드',
  vix: 'VIX',
  us10y: '미국 10년물',
};

/** Names in the weather card's signal list. */
export const SIGNAL_SHORT: Readonly<Record<MarketSignalId, string>> = {
  curve: '장단기 금리차',
  highYield: '하이일드 스프레드',
  vix: 'VIX',
  us10y: '미국 10년물',
};

export const WEATHER_TEXT: Readonly<Record<MarketWeatherKind, string>> = {
  clear: '맑음',
  'partly-cloudy': '구름 조금',
  rain: '비',
};

/**
 * The figure a signal is judged on, as the list shows it: the curve and spread levels, VIX, and the
 * 10-year yield's one-month change ("1개월 +0.52%p"); "—" without a value.
 */
export function signalFigure(signal: MarketWeatherSignal): string {
  return signal.id === 'us10y' ? `1개월 ${formatSignalChange('us10y', signal.change)}` : formatSignalValue(signal.id, signal.value);
}

const TWO = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 2, maximumFractionDigits: 2 });

/** "0.29%p", "3.52%", "28.44"; "—" without a value. VIX is index points, the curve a yield difference. */
export function formatSignalValue(id: MarketSignalId, value: number | null): string {
  if (value === null) return MISSING;
  if (id === 'vix') return TWO.format(value);
  return id === 'curve' ? `${formatSigned(value, 2)}%p` : `${TWO.format(value)}%`;
}

/** "+0.12%p", "−1.30"; percent series change in percentage points. */
export function formatSignalChange(id: MarketSignalId, change: number | null): string {
  if (change === null) return MISSING;
  return id === 'vix' ? formatSigned(change, 2) : `${formatSigned(change, 2)}%p`;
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
