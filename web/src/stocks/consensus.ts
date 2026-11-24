import type { ConsensusChange, ConsensusPoint, StockCurrency, StockOpinion } from '../lib/model.ts';
import { formatPrice } from '../lib/stocks.ts';

export const OPINION_LABELS: Readonly<Record<StockOpinion, string>> = {
  'strong-sell': '적극 매도',
  sell: '매도',
  hold: '중립',
  buy: '매수',
  'strong-buy': '적극 매수',
};

const FIELD_LABELS = { opinion: '투자의견', target: '목표주가', eps: '12개월 EPS 추정치' } as const;

/** Gap of the target over the current price in percent (positive: upside); null without both. */
export function targetGap(target: number | null, price: number | null): number | null {
  if (target === null || price === null || price <= 0) return null;
  return (target / price - 1) * 100;
}

function shiftDate(date: string, days: number): string {
  const d = new Date(`${date}T00:00:00Z`);
  d.setUTCDate(d.getUTCDate() + days);
  return d.toISOString().slice(0, 10);
}

/**
 * Change in percent of the newest EPS estimate against the newest one stored at least `days` earlier;
 * null when the history is shorter or that base is zero. A negative base counts by its size.
 */
export function epsChange(history: readonly ConsensusPoint[], days: number): number | null {
  const last = history.at(-1);
  if (last === undefined) return null;
  const cutoff = shiftDate(last.date, -days);
  let base: ConsensusPoint | undefined;
  for (const point of history) {
    if (point.date > cutoff) break;
    base = point;
  }
  if (base === undefined || base.value === 0) return null;
  return (last.value - base.value) / Math.abs(base.value) * 100;
}

/** "B증권 목표주가 90,000원 → 100,000원"; the consensus itself is "컨센서스". */
export function changeText(change: ConsensusChange, currency: StockCurrency): string {
  const who = change.broker ?? '컨센서스';
  const values = change.field === 'opinion'
    ? `${OPINION_LABELS[change.from]} → ${OPINION_LABELS[change.to]}`
    : `${formatPrice(change.from, currency)} → ${formatPrice(change.to, currency)}`;
  return `${who} ${FIELD_LABELS[change.field]} ${values}`;
}
