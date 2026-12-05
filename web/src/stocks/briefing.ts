// The home's 오늘 cards that read only what the page already holds: open theses close to their target
// (가설 근접) and the three lines of the 아침 요약 card.
import { formatChangeRate } from '../lib/format.ts';
import { type MarketEvent, marketEvents } from './marketSchedule.ts';
import type { MarketIndex, PriceAlert, StockEvent, StockQuote, StockThesis } from './model.ts';
import { stockEventTitle } from './stockEvents.ts';
import { marketOf } from './stocks.ts';

/** 가설 근접 lists open theses whose target is at most this far from the price (fraction of the price). */
export const NEAR_WITHIN = 0.05;

/**
 * An open thesis against the price now: `left` is the move still needed to the target as a fraction of
 * the price (0 once the price is at or past it), `progress` how far the price came from the start price
 * toward the target (0..1).
 */
export interface NearThesis {
  thesis: StockThesis;
  price: number;
  left: number;
  progress: number;
}

/**
 * Open theses within NEAR_WITHIN of their target, nearest first. The price is the quote (`prices`) or
 * else the newest stored close; a thesis with neither is left out. Judging stays with the closes: a
 * price past the target shows as reached, not achieved.
 */
export function nearTheses(theses: readonly StockThesis[], prices: ReadonlyMap<string, number>): NearThesis[] {
  const out: NearThesis[] = [];
  for (const thesis of theses) {
    if (thesis.status !== 'open') continue;
    const price = prices.get(thesis.symbol) ?? thesis.latest?.close;
    if (price === undefined || price <= 0) continue;
    const up = thesis.direction === 'up';
    const left = Math.max(0, (up ? thesis.targetPrice - price : price - thesis.targetPrice) / price);
    if (left > NEAR_WITHIN) continue;
    const span = thesis.targetPrice - thesis.startPrice;
    const progress = span === 0 ? 1 : Math.min(1, Math.max(0, (price - thesis.startPrice) / span));
    out.push({ thesis, price, left, progress });
  }
  return out.sort((a, b) => a.left - b.left);
}

/** What the 아침 요약 lines read; each part is null while unknown. */
export interface BriefingInput {
  today: string;
  indices: readonly MarketIndex[] | null;
  /** Quotes of the watchlist. */
  quotes: readonly StockQuote[] | null;
  events: readonly StockEvent[] | null;
  near: number | null;
  alerts: readonly PriceAlert[] | null;
}

function marketEventText(e: MarketEvent): string {
  return e.time === null ? e.title : `${e.title} ${e.time}`;
}

function stockEventText(e: StockEvent): string {
  return e.timing === null ? stockEventTitle(e) : `${stockEventTitle(e)}(${e.timing === 'pre' ? '장 전' : '장 마감 후'})`;
}

/**
 * The 아침 요약 card's lines: the US session overnight (Nasdaq and how many US watchlist symbols rose),
 * today's market and watchlist events, and the open theses near their target with the price alerts
 * still waiting to fire.
 */
export function briefingLines({ today, indices, quotes, events, near, alerts }: BriefingInput): string[] {
  const lines: string[] = [];
  const nasdaq = indices?.find((index) => index.code === 'COMP');
  const us = (quotes ?? []).filter((q) => marketOf(q.symbol) === 'US' && q.changeRate !== null);
  const parts: string[] = [];
  if (nasdaq !== undefined && nasdaq.changeRate !== null) parts.push(`나스닥 ${formatChangeRate(nasdaq.changeRate)}`);
  if (us.length > 0) parts.push(`관심 ${us.length}종목 중 ${us.filter((q) => (q.changeRate ?? 0) > 0).length}종목 상승`);
  if (parts.length > 0) lines.push(`밤사이 미국: ${parts.join(', ')}`);

  const todays = [
    ...(events ?? []).filter((e) => e.date === today).map(stockEventText),
    ...marketEvents(today, today).map(marketEventText),
  ];
  lines.push(`오늘 일정: ${todays.length === 0 ? '없음' : todays.join(', ')}`);

  const waiting = alerts?.filter((a) => a.armed).length;
  const counts = [near === null ? null : `가설 근접 ${near}건`, waiting === undefined ? null : `알림 대기 ${waiting}건`];
  if (counts.some((c) => c !== null)) lines.push(counts.filter((c) => c !== null).join(' · '));
  return lines;
}
