import type {
  FundamentalField,
  FundamentalReason,
  FundamentalsSnapshot,
  StockCurrency,
  StockFundamentals,
} from './model.ts';

/** Stats-row figures of the stock detail, in order; 52-week range sits between these and foreign ownership. */
export const FUNDAMENTAL_STATS: readonly { field: FundamentalField; label: string }[] = [
  { field: 'marketCap', label: '시가총액' },
  { field: 'per', label: 'PER' },
  { field: 'pbr', label: 'PBR' },
  { field: 'dividendYield', label: '배당수익률' },
];

const REASON_TEXT: Record<FundamentalReason, string> = {
  'not-configured': '출처 키 없음',
  'not-covered': '출처에 없는 종목',
  'not-applicable': '해당 없음',
  'no-data': '자료 없음',
  deficit: '적자',
  impaired: '자본잠식',
  upstream: '수집 실패',
};

const ONE_DIGIT = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 1, maximumFractionDigits: 1 });
const WHOLE = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 0 });

/** 1,057.6조원, 8,635억원; $4.98T, $417.2B, $950.0M. */
export function formatMarketCap(value: number, currency: StockCurrency): string {
  if (currency === 'KRW') {
    return value >= 1e12 ? `${ONE_DIGIT.format(value / 1e12)}조원` : `${WHOLE.format(value / 1e8)}억원`;
  }
  if (value >= 1e12) return `$${(value / 1e12).toFixed(2)}T`;
  if (value >= 1e9) return `$${(value / 1e9).toFixed(1)}B`;
  return `$${(value / 1e6).toFixed(1)}M`;
}

function formatFigure(field: FundamentalField, value: number, currency: StockCurrency): string {
  switch (field) {
    case 'marketCap':
      return formatMarketCap(value, currency);
    case 'per':
    case 'pbr':
      return `${value.toFixed(2)}배`;
    default:
      return `${value.toFixed(2)}%`;
  }
}

/** One stats-row cell: the figure, or N/A with the reason it is missing. */
export interface FundamentalCell {
  text: string;
  reason: string | null;
}

/**
 * The cell of field in the stored fundamentals; null data is still loading. A missing snapshot says
 * why: KIS is not configured, the account does not track the stock, or the first run is pending.
 */
export function fundamentalCell(data: StockFundamentals | null, field: FundamentalField): FundamentalCell {
  if (data === null) return { text: '…', reason: null };
  const latest = data.latest;
  if (latest === null) {
    const reason = !data.configured ? '한국투자증권 미설정' : !data.tracked ? '관심·보유 종목만 수집' : '수집 대기';
    return { text: 'N/A', reason };
  }
  const value = latest[field];
  if (typeof value === 'number') return { text: formatFigure(field, value, latest.currency), reason: null };
  const why = latest.missing[field];
  return { text: 'N/A', reason: why === undefined ? null : REASON_TEXT[why] };
}

/** Where the snapshot came from: 11/23 수집 · 시세 한국투자증권 · 재무 DART 2025 사업보고서. */
export function fundamentalsNote(latest: FundamentalsSnapshot): string {
  const date = `${Number(latest.date.slice(5, 7))}/${Number(latest.date.slice(8, 10))} 수집`;
  const parts = [date, '시세 한국투자증권'];
  if (latest.statementSource === 'dart' && latest.period !== null) {
    parts.push(`재무 DART ${latest.period} 사업보고서`);
  } else if (latest.statementSource === 'kis') {
    parts.push('재무 한국투자증권 · 배당 최근 1년');
  }
  return parts.join(' · ');
}
