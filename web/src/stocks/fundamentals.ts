import type {
  FundamentalField,
  FundamentalReason,
  FundamentalsSnapshot,
  StockCurrency,
  StockFundamentals,
} from './model.ts';
import { formatLargeAmount, formatMultiple, MISSING } from '../lib/format.ts';

const REASON_TEXT: Record<FundamentalReason, string> = {
  'not-configured': '출처 키 없음',
  'not-covered': '출처에 없는 종목',
  'not-applicable': '해당 없음',
  'no-data': '자료 없음',
  deficit: '적자',
  impaired: '자본잠식',
  upstream: '수집 실패',
};

function formatFigure(field: FundamentalField, value: number, currency: StockCurrency): string {
  switch (field) {
    case 'marketCap':
      return formatLargeAmount(value, currency);
    case 'per':
    case 'pbr':
      return formatMultiple(value);
    default:
      return `${value.toFixed(2)}%`;
  }
}

/** One stats-row cell: the figure, or the dash with the reason it is missing. */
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
    const reason = !data.configured ? '한국투자증권 미설정' : !data.tracked ? '관심 종목만 수집' : '수집 대기';
    return { text: MISSING, reason };
  }
  const value = latest[field];
  if (typeof value === 'number') return { text: formatFigure(field, value, latest.currency), reason: null };
  const why = latest.missing[field];
  return { text: MISSING, reason: why === undefined ? null : REASON_TEXT[why] };
}

/**
 * What the figures of a snapshot are measured on, in a word or two beside each: a domestic stock's last
 * business report; a US stock's EPS and BPS as KIS gives them (the last fiscal year for some stocks, the
 * last four quarters for others) and a year of dividends. The multiple bands are on the last four
 * quarters, so the two differ.
 */
export function fundamentalsBasis(latest: FundamentalsSnapshot): Record<'per' | 'pbr' | 'dividendYield', string> {
  const year = latest.statementSource === 'dart' ? latest.period : null;
  return year === null
    ? { per: '최근 실적', pbr: '최근 결산', dividendYield: '최근 1년 배당' }
    : { per: `${year}년 실적`, pbr: `${year}년 말`, dividendYield: `${year}년 배당` };
}

/** Where the snapshot came from: 11/23 수집 · 시세 한국투자증권 · 재무 DART 2025 사업보고서. */
export function fundamentalsNote(latest: FundamentalsSnapshot): string {
  const date = `${Number(latest.date.slice(5, 7))}/${Number(latest.date.slice(8, 10))} 수집`;
  const parts = [date, '시세 한국투자증권'];
  if (latest.statementSource === 'dart' && latest.period !== null) {
    parts.push(`재무 DART ${latest.period} 사업보고서`);
  } else if (latest.statementSource === 'kis') {
    parts.push('재무 한국투자증권(종목마다 지난 사업연도 또는 최근 4분기)', `배당 ${latest.dividendSource === 'yahoo' ? '야후 ' : ''}최근 1년`);
  }
  return parts.join(' · ');
}
