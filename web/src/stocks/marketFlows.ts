// Display helpers of the home page's 수급 section (GET /api/stocks/market-flows). The figures are shown
// only: neither the grades nor the trading engine read them.
import type {
  FlowMarket,
  InstitutionFlows,
  InvestorKind,
  MarketFlowId,
  MarketFlows,
  MarketFlowSeries,
  MarketFlowSourceId,
  MarketPoint,
  SentimentStatus,
} from './model.ts';

/** Rows of the investor table: the totals, the seven kinds of institutions indented under 기관. */
export const INVESTOR_ROWS: readonly { kind: InvestorKind; label: string; sub?: boolean }[] = [
  { kind: 'foreigner', label: '외국인' },
  { kind: 'institution', label: '기관' },
  { kind: 'pensionFund', label: '연기금 등', sub: true },
  { kind: 'financialInvestment', label: '금융투자', sub: true },
  { kind: 'trust', label: '투신', sub: true },
  { kind: 'privateEquityFund', label: '사모', sub: true },
  { kind: 'insurance', label: '보험', sub: true },
  { kind: 'bank', label: '은행', sub: true },
  { kind: 'otherFinancialInstitution', label: '기타금융', sub: true },
  { kind: 'individual', label: '개인' },
  { kind: 'otherCorporation', label: '기타법인' },
];

/** The stock flows' kinds of institutions in the order and with the labels of INVESTOR_ROWS. */
export const INSTITUTION_ROWS: readonly { key: keyof InstitutionFlows; label: string }[] = [
  { key: 'pension', label: '연기금 등' },
  { key: 'financialInvestment', label: '금융투자' },
  { key: 'trust', label: '투신' },
  { key: 'privateEquity', label: '사모' },
  { key: 'insurance', label: '보험' },
  { key: 'bank', label: '은행' },
  { key: 'otherFinancial', label: '기타금융' },
];

export const MARKET_LABEL: Readonly<Record<FlowMarket, string>> = { KOSPI: '코스피', KOSDAQ: '코스닥' };

export const SOURCE_LABEL: Readonly<Record<MarketFlowSourceId, string>> = {
  kis: '한국투자증권', toss: '토스증권', kofia: '금융투자협회(공공데이터포털)', fred: 'FRED', yahoo: 'Yahoo Finance',
};

/** The series id of market (or of the whole market, ''), or of the ETF symbol. */
export function seriesOf(data: MarketFlows, id: MarketFlowId, market: FlowMarket | '' = '', symbol: string | null = null): MarketFlowSeries | null {
  return data.series.find((s) => s.id === id && s.market === market && s.symbol === symbol) ?? null;
}

export function statusOf(data: MarketFlows, source: MarketFlowSourceId): SentimentStatus {
  return data.sources.find((s) => s.id === source)?.status ?? 'pending';
}

/** The newest point; null without one. */
export function latest(history: readonly MarketPoint[]): MarketPoint | null {
  return history[history.length - 1] ?? null;
}

/** The sum of the newest `n` points; null with fewer. */
export function sumLast(history: readonly MarketPoint[], n: number): number | null {
  if (history.length < n) return null;
  return history.slice(-n).reduce((sum, p) => sum + p.value, 0);
}

/** The newest value less the one `n` points before it; null without a point that far back. */
export function changeOver(history: readonly MarketPoint[], n: number): number | null {
  const last = history[history.length - 1];
  const base = history[history.length - 1 - n];
  return last === undefined || base === undefined ? null : last.value - base.value;
}

/** The change over `n` points in percent of the earlier value; null without it or from zero. */
export function rateOver(history: readonly MarketPoint[], n: number): number | null {
  const base = history[history.length - 1 - n];
  const change = changeOver(history, n);
  return change === null || base === undefined || base.value === 0 ? null : (change / base.value) * 100;
}

/** The Seoul date (YYYY-MM-DD) and minutes after midnight of a time. */
function seoul(at: Date): { date: string; minutes: number } {
  const local = new Date(at.getTime() + 9 * 3_600_000);
  return { date: local.toISOString().slice(0, 10), minutes: local.getUTCHours() * 60 + local.getUTCMinutes() };
}

/** Toss's investor figures and KIS's program trading of a day are final around 18:00 Seoul. */
const FINAL_MINUTES = 18 * 60;

/**
 * "HH:MM" of the store when the newest point is a provisional figure of the day it was stored: dated
 * that Seoul day and stored before 18:00; null for a final one.
 */
export function provisionalAt(series: MarketFlowSeries | null): string | null {
  const last = series === null ? null : latest(series.history);
  if (series?.updatedAt == null || last === null) return null;
  const at = seoul(new Date(series.updatedAt));
  if (at.date !== last.date || at.minutes >= FINAL_MINUTES) return null;
  return `${String(Math.floor(at.minutes / 60)).padStart(2, '0')}:${String(at.minutes % 60).padStart(2, '0')}`;
}

/** Contracts with a thousands separator: 300,000계약. */
export function formatContracts(value: number): string {
  return `${new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 0 }).format(value)}계약`;
}
