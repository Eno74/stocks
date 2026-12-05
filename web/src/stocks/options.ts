// Option metrics card (#32): cell text and the summary over the stored days.
import type { OptionSnapshot } from './model.ts';

/** Snapshots back to compare with: about a month of sessions. */
export const MONTH_SESSIONS = 21;
/** Stored days below which the one-year position of the volatility says too little to show. */
export const RANK_MIN_DAYS = 20;

/** An annualized volatility in percent: "31.2%" for 0.312. */
export function volText(v: number): string {
  return `${(v * 100).toFixed(1)}%`;
}

/** Volatility points, signed: "+4.2%p" for 0.042, "0.0%p" for less than 0.05 points; "—" without one. */
export function volPointsText(v: number | null): string {
  if (v === null) return '—';
  const text = Math.abs(v * 100).toFixed(1);
  if (text === '0.0') return '0.0%p';
  return `${v > 0 ? '+' : '-'}${text}%p`;
}

/** A move either way: "±6.3%" for 0.063. */
export function moveRangeText(move: number): string {
  return `±${(move * 100).toFixed(1)}%`;
}

/** The typical one-session move an annualized volatility implies over 252 sessions a year. */
export function dailyMove(iv: number): number {
  return iv / Math.sqrt(252);
}

/** Calendar days from one YYYY-MM-DD date to another. */
export function daysBetween(from: string, to: string): number {
  return Math.round((Date.parse(`${to}T00:00:00Z`) - Date.parse(`${from}T00:00:00Z`)) / 86_400_000);
}

export interface OptionSummary {
  last: OptionSnapshot;
  /** Change of iv and skew since MONTH_SESSIONS stored days before the last; null without that many. */
  ivChange: number | null;
  skewChange: number | null;
  /** Where the last iv lies between the lowest and highest stored (0 lowest, 1 highest); null below RANK_MIN_DAYS days or a flat series. */
  ivRank: number | null;
  ivLow: number;
  ivHigh: number;
  days: number;
}

/** The newest snapshot and how it compares with the stored ones (oldest first); null without any. */
export function summarizeOptions(snapshots: readonly OptionSnapshot[]): OptionSummary | null {
  const last = snapshots.at(-1);
  if (last === undefined) return null;
  const before = snapshots.at(-1 - MONTH_SESSIONS) ?? null;
  const ivs = snapshots.map((s) => s.iv);
  const ivLow = Math.min(...ivs);
  const ivHigh = Math.max(...ivs);
  return {
    last,
    ivChange: before === null ? null : last.iv - before.iv,
    skewChange: before === null || before.skew === null || last.skew === null ? null : last.skew - before.skew,
    ivRank: snapshots.length < RANK_MIN_DAYS || ivHigh === ivLow ? null : (last.iv - ivLow) / (ivHigh - ivLow),
    ivLow,
    ivHigh,
    days: snapshots.length,
  };
}
