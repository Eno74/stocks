import { formatLargeAmount } from '../lib/format.ts';
import type { ForeignRate } from './model.ts';

const WHOLE = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 0 });

/** A signed KRW amount: +1.23조, −4,264억, +3.50억; under 500만 is 0원. */
export function formatFlowAmount(value: number): string {
  return Math.abs(value) < 5e6 ? '0원' : formatLargeAmount(value, 'KRW', true);
}

/** Shares, in 만 from ten thousand: 8,434만 주, 2,500주; signed: +18만 주, −300주, 0주. */
export function formatShares(value: number, signed = false): string {
  const abs = Math.abs(value);
  const text = abs >= 1e4 ? `${WHOLE.format(abs / 1e4)}만 주` : `${WHOLE.format(abs)}주`;
  const sign = value < 0 ? '−' : signed && value > 0 ? '+' : '';
  return `${sign}${text}`;
}

/** Percent change of a balance that moved by change to reach balance; null without a base. */
export function changeRate(balance: number, change: number | null): number | null {
  if (change === null) return null;
  const base = balance - change;
  return base > 0 ? (change / base) * 100 : null;
}

/**
 * Change of foreign ownership (percentage points) from the newest stored day at least `days` calendar
 * days before the newest one; null without a day that far back.
 */
export function foreignChange(rates: readonly ForeignRate[], days: number): number | null {
  const last = rates.at(-1);
  if (last === undefined) return null;
  const cutoff = new Date(Date.parse(`${last.date}T00:00:00Z`) - days * 86_400_000).toISOString().slice(0, 10);
  const before = rates.findLast((r) => r.date <= cutoff);
  return before === undefined ? null : last.rate - before.rate;
}
