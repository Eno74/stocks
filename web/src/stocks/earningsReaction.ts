// Post-earnings price reaction card (#14): labels and cell text.
import type { EarningsReaction, ReactionIndex } from './model.ts';
import { formatRate } from './stocks.ts';

export const REACTION_INDEX_NAMES: Readonly<Record<ReactionIndex, string>> = {
  KOSPI: '코스피',
  KOSDAQ: '코스닥',
  SPX: 'S&P 500',
};

/** "+1.23%" for a ratio of 0.0123; "—" without one. */
export function moveText(change: number | null): string {
  return change === null ? '—' : formatRate(change * 100);
}

/** A difference of two returns in percentage points: "+1.20%p" for 0.012; "—" without one. */
export function excessText(excess: number | null): string {
  if (excess === null) return '—';
  const text = Math.abs(excess * 100).toFixed(2);
  if (text === '0.00') return '0.00%p';
  return `${excess > 0 ? '+' : '-'}${text}%p`;
}

/** "3/8": n of the count; "—" when nothing was counted. */
export function countText(n: number, count: number): string {
  return count === 0 ? '—' : `${n}/${count}`;
}

/**
 * When a release came out relative to the session: EDGAR's acceptance time gives before the open,
 * during the session or after the close; DART gives dates only, so its time is unknown.
 */
export function releaseTiming(release: EarningsReaction): string {
  if (release.timing === 'pre') return '장 시작 전';
  if (release.timing === 'post') return '장 마감 후';
  return release.source === 'edgar' ? '장중' : '시각 모름';
}

/** Whether any release has at least one horizon measured. */
export function anyMeasured(releases: readonly EarningsReaction[]): boolean {
  return releases.some((r) => r.moves.some((m) => m !== null));
}
