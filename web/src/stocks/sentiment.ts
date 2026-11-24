// Display helpers of the auxiliary sentiment card (#24). The values are context only: the grades never
// read them.
import type {
  MarketPoint,
  MarketSentiment,
  SentimentIndicatorId,
  SentimentSourceId,
  SentimentStatus,
} from './model.ts';

export const SENTIMENT_LABEL: Readonly<Record<SentimentIndicatorId, string>> = {
  putCallVolume: '풋/콜 거래량',
  putCallOpenInterest: '풋/콜 미결제약정',
  vkospi: 'VKOSPI',
  atmIv: 'ATM 내재변동성',
  vxn: 'VXN (나스닥100)',
  dram: 'DRAM',
  flash: '플래시메모리',
  stockIv: '종목 변동성',
};

/** Why a source has no current value; null when it is fine. */
export function sourceNote(status: SentimentStatus): string | null {
  switch (status) {
    case 'ok': return null;
    case 'unconfigured': return '설정 필요';
    case 'unregistered': return '신청 대기';
    case 'pending': return '수집 전';
    case 'failed': return '최근 수집 실패';
  }
}

export function statusOf(sentiment: MarketSentiment, source: SentimentSourceId): SentimentStatus {
  return sentiment.sources.find((s) => s.id === source)?.status ?? 'pending';
}

/** Latest minus the point before it; null with fewer than two points. */
export function dailyChange(history: readonly MarketPoint[]): number | null {
  const last = history[history.length - 1];
  const prev = history[history.length - 2];
  return last === undefined || prev === undefined ? null : last.value - prev.value;
}

/**
 * Percent change of the latest monthly point against the point `months` earlier (both dated the 1st);
 * null when that month is not stored.
 */
export function monthlyChange(history: readonly MarketPoint[], months: number): number | null {
  const last = history[history.length - 1];
  if (last === undefined) return null;
  const year = Number(last.date.slice(0, 4));
  const month = Number(last.date.slice(5, 7)) - months;
  const at = new Date(Date.UTC(year, month - 1, 1)).toISOString().slice(0, 10);
  const base = history.find((p) => p.date === at);
  return base === undefined || base.value === 0 ? null : (last.value / base.value - 1) * 100;
}

/** Two decimals: put/call ratios, volatility points and index levels alike. */
export const SENTIMENT_NUMBER = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 2, maximumFractionDigits: 2 });
const ONE_SIGNED = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 1, maximumFractionDigits: 1, signDisplay: 'exceptZero' });
const TWO_SIGNED = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 2, maximumFractionDigits: 2, signDisplay: 'exceptZero' });

export function formatDelta(value: number | null): string {
  return value === null ? '—' : TWO_SIGNED.format(value);
}

export function formatPercentChange(value: number | null): string {
  return value === null ? '—' : `${ONE_SIGNED.format(value)}%`;
}

/** "11/20" for a day, "2026.10" for a month. */
export function formatSentimentDate(date: string, monthly: boolean): string {
  if (monthly) return `${date.slice(0, 4)}.${date.slice(5, 7)}`;
  return `${Number(date.slice(5, 7))}/${Number(date.slice(8, 10))}`;
}
