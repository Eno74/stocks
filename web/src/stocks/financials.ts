// 재무 table of the value sub-tab: the stored quarters behind the multiple bands (TTM flows, quarter-end
// equity), laid out as the three fiscal years before the newest one and the quarters of the newest year.
import { formatFixed, formatPointChange, formatSigned, MINUS, MISSING } from '../lib/format.ts';
import type { StockCurrency, ValuationStatement } from './model.ts';

export interface FinancialColumn {
  /** "2025" for the four quarters to the year's last stored quarter; "26.3Q" for one of the newest year. */
  label: string;
  statement: ValuationStatement;
}

export type FinancialRowId = 'revenue' | 'operatingIncome' | 'netIncome' | 'operatingMargin' | 'roe';

export const FINANCIAL_ROWS: readonly { id: FinancialRowId; label: string; ratio: boolean }[] = [
  { id: 'revenue', label: '매출', ratio: false },
  { id: 'operatingIncome', label: '영업이익', ratio: false },
  { id: 'netIncome', label: '순이익', ratio: false },
  { id: 'operatingMargin', label: '영업이익률', ratio: true },
  { id: 'roe', label: 'ROE', ratio: true },
];

/** "26.3Q" for a quarter ending 2026-09-30: the calendar quarter its end falls in. */
export function quarterLabel(end: string): string {
  return `${end.slice(2, 4)}.${Math.ceil(Number(end.slice(5, 7)) / 3)}Q`;
}

/**
 * The table's columns, oldest first: for each of the three years before the newest quarter's year the
 * year's last stored quarter (a December quarter is the fiscal year of a December filer), then up to two
 * newest quarters of the newest year. Every figure is the trailing twelve months to its quarter.
 */
export function financialColumns(statements: readonly ValuationStatement[]): FinancialColumn[] {
  const latest = statements.at(-1);
  if (latest === undefined) return [];
  const year = Number(latest.end.slice(0, 4));
  const columns: FinancialColumn[] = [];
  for (let y = year - 3; y < year; y++) {
    const last = statements.findLast((s) => s.end.startsWith(`${y}-`));
    if (last !== undefined) columns.push({ label: String(y), statement: last });
  }
  for (const s of statements.filter((s) => s.end.startsWith(`${year}-`)).slice(-2)) {
    columns.push({ label: quarterLabel(s.end), statement: s });
  }
  return columns;
}

/** The statement a year before the newest one (same quarter end month), which the 전년 대비 column compares with. */
export function yearEarlier(statements: readonly ValuationStatement[]): ValuationStatement | null {
  const latest = statements.at(-1);
  if (latest === undefined) return null;
  const month = `${Number(latest.end.slice(0, 4)) - 1}${latest.end.slice(4, 7)}`;
  return statements.find((s) => s.end.startsWith(month)) ?? null;
}

/** A row's value in one statement: an amount, or a ratio in percent; null when an input is missing. */
export function financialValue(s: ValuationStatement, id: FinancialRowId): number | null {
  switch (id) {
    case 'revenue':
    case 'operatingIncome':
    case 'netIncome':
      return s[id];
    case 'operatingMargin':
      return s.operatingIncome === null || s.revenue === null || s.revenue <= 0 ? null : (s.operatingIncome / s.revenue) * 100;
    case 'roe':
      return s.netIncome === null || s.equity === null || s.equity <= 0 ? null : (s.netIncome / s.equity) * 100;
  }
}

/**
 * Year-over-year change of a row: percent for an amount (null unless the year before was positive, as a
 * swing out of a loss has no meaningful rate), percentage points for a ratio.
 */
export function financialChange(now: ValuationStatement, before: ValuationStatement | null, id: FinancialRowId, ratio: boolean): number | null {
  if (before === null) return null;
  const a = financialValue(now, id);
  const b = financialValue(before, id);
  if (a === null || b === null) return null;
  if (ratio) return a - b;
  return b > 0 ? ((a - b) / b) * 100 : null;
}

/** The unit amounts are shown in: 억원 for won, millions of dollars otherwise. */
export const FINANCIAL_UNIT: Readonly<Record<StockCurrency, { size: number; label: string }>> = {
  KRW: { size: 1e8, label: '억원' },
  USD: { size: 1e6, label: '백만 달러' },
};

/** One cell: an amount in the unit without decimals ("182,400", "−1,200"), a ratio with one ("12.0%"). */
export function financialCell(value: number | null, ratio: boolean, currency: StockCurrency): string {
  if (value === null) return MISSING;
  const shown = ratio ? value : value / FINANCIAL_UNIT[currency].size;
  const text = formatFixed(Math.abs(shown), ratio ? 1 : 0);
  const sign = shown < 0 && text !== formatFixed(0, ratio ? 1 : 0) ? MINUS : '';
  return ratio ? `${sign}${text}%` : `${sign}${text}`;
}

/** The 전년 대비 cell: "+12.4%" for an amount, "+1.1%p" for a ratio. */
export function financialChangeText(change: number | null, ratio: boolean): string {
  if (change === null) return MISSING;
  return ratio ? formatPointChange(change) : `${formatSigned(change, 1)}%`;
}
