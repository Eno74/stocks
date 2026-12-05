// Earnings surprise card (#31): labels and cell text.
import type { EarningsSurprise, SurpriseStat } from './model.ts';
import { formatPrice, formatRate } from './stocks.ts';

/** "$1.23" or "-$0.05"; "—" without a figure. */
export function epsText(eps: number | null): string {
  return eps === null ? '—' : formatPrice(eps, 'USD');
}

/** "+4.50%" for a surprise of 0.045; "—" without one. */
export function surpriseText(surprise: number | null): string {
  return surprise === null ? '—' : formatRate(surprise * 100);
}

/** The fiscal quarter by the month it ends: "2026.03". */
export function quarterLabel(quarter: string): string {
  return quarter.slice(0, 7).replace('-', '.');
}

/** "상회 5 · 하회 2 / 8" over the counted quarters; "—" when none was counted. */
export function beatText(stat: SurpriseStat): string {
  return stat.count === 0 ? '—' : `상회 ${stat.beat} · 하회 ${stat.miss} / ${stat.count}`;
}

/** When the results came out relative to the session, as Alpha Vantage records it. */
export function reportTiming(q: EarningsSurprise): string {
  if (q.timing === 'pre') return '장 시작 전';
  if (q.timing === 'post') return '장 마감 후';
  return '';
}
