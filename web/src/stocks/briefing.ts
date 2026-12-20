// The home's lead and 오늘 cards that read only what the page already holds: open theses close to their
// target (가설 근접), and the 아침 요약's headline and labelled lines.
import { formatChangeRate, formatFixed } from '../lib/format.ts';
import { OPINION_LABELS } from './consensus.ts';
import { alertConditionText } from './alerts.ts';
import { type MarketEvent, marketEvents } from './marketSchedule.ts';
import type { MarketIndex, MarketWeather, PriceAlert, RecentFiling, RecentFilings, StockEvent, StockQuote, StockThesis } from './model.ts';
import { stockEventTitle } from './stockEvents.ts';
import { currencyOf, formatPrice, marketOf } from './stocks.ts';

/** 가설 근접 lists open theses whose target is at most this far from the price (fraction of the price). */
export const NEAR_WITHIN = 0.05;

/** How far back a fired alert still counts as news in the 알림 line. */
const FIRED_WITHIN_MS = 24 * 3_600_000;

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

/** "2.8% 남음", or "목표 도달" once the price is at or past the target. */
export function nearLeftText(left: number): string {
  return left === 0 ? '목표 도달' : `${formatFixed(left * 100, 1)}% 남음`;
}

/** What the 아침 요약 reads; each part is null while unknown. */
export interface BriefingInput {
  now: Date;
  /** Today in Seoul, YYYY-MM-DD. */
  today: string;
  indices: readonly MarketIndex[] | null;
  /** Quotes of the watchlist. */
  quotes: readonly StockQuote[] | null;
  events: readonly StockEvent[] | null;
  near: readonly NearThesis[] | null;
  alerts: readonly PriceAlert[] | null;
  weather: MarketWeather | null;
  recent: RecentFilings | null;
}

/** One labelled line under the headline. */
export interface BriefingLine {
  label: string;
  text: string;
}

/**
 * The headline: the watchlist's biggest move, then the thesis nearest its target (or, without one, the
 * market weather's risk signals). Names take no particle, as in a market headline, so foreign names
 * read as well as Korean ones. Null while nothing is known.
 */
export function briefingHeadline({ quotes, near, weather }: Pick<BriefingInput, 'quotes' | 'near' | 'weather'>): string | null {
  let mover: StockQuote | null = null;
  for (const q of quotes ?? []) {
    if (q.changeRate !== null && (mover === null || Math.abs(q.changeRate) > Math.abs(mover.changeRate ?? 0))) mover = q;
  }
  const rate = mover?.changeRate ?? null;
  const move = mover === null || rate === null
    ? null
    : formatFixed(Math.abs(rate), 2) === formatFixed(0, 2)
      ? { lead: '관심 종목 시세가 전일과 같고', alone: '관심 종목 시세가 전일과 같습니다' }
      : {
        lead: `${mover.name} ${formatFixed(Math.abs(rate), 2)}% ${rate > 0 ? '올라' : '내려'} 관심 종목 가운데 가장 크게 움직였고`,
        alone: `${mover.name} ${formatFixed(Math.abs(rate), 2)}% ${rate > 0 ? '올라' : '내려'} 관심 종목 가운데 가장 크게 움직였습니다`,
      };
  const first = near?.[0];
  const risks = weather?.weather == null ? 0 : weather.risks;
  const tail = first !== undefined
    ? first.left === 0
      ? `${first.thesis.name} 가설이 목표가에 닿았습니다`
      : `${first.thesis.name} 가설은 목표가까지 ${formatFixed(first.left * 100, 1)}% 남았습니다`
    : risks > 0 ? `시장 날씨의 위험 신호가 ${risks}개 켜졌습니다` : null;
  if (move === null) return tail === null ? null : `${tail}.`;
  return tail === null ? `${move.alone}.` : `${move.lead}, ${tail}.`;
}

function marketEventText(e: MarketEvent): string {
  return e.time === null ? e.title : `${e.title} ${e.time}`;
}

function stockEventText(e: StockEvent): string {
  return e.timing === null ? stockEventTitle(e) : `${stockEventTitle(e)}(${e.timing === 'pre' ? '장 시작 전' : '장 마감 후'})`;
}

/** "가람전자 분기보고서", "가람전자 목표주가 160,300원에서 171,900원", "Acme Robotics 투자의견 매수에서 중립". */
export function recentFilingText(item: RecentFiling): string {
  if (item.filing !== null) return `${item.name} ${item.filing.title}`;
  const r = item.report;
  if (r.field === 'opinion') return `${item.name} 투자의견 ${OPINION_LABELS[r.from]}에서 ${OPINION_LABELS[r.to]}`;
  const currency = currencyOf(item.symbol);
  return `${item.name} 목표주가 ${formatPrice(r.from, currency)}에서 ${formatPrice(r.to, currency)}`;
}

/** Where a recent item came from: "공시", the broker's "두레투자 리포트", or "두레투자 외 2건". */
export function recentFilingSource(item: RecentFiling): string {
  if (item.filing !== null) return '공시';
  const broker = item.report.broker ?? '컨센서스';
  return item.changes > 1 ? `${broker} 외 ${item.changes - 1}건` : `${broker} 리포트`;
}

/**
 * The lines under the headline: the US session (Nasdaq, S&P 500 and how many US watchlist symbols rose),
 * today's market and watchlist events, the week's new filings and reports, and the price alerts with the
 * theses near target. A part still unknown leaves its line out; today's events are always known.
 */
export function briefingLines({ now, today, indices, quotes, events, near, alerts, recent }: BriefingInput): BriefingLine[] {
  const lines: BriefingLine[] = [];
  const index = (code: MarketIndex['code'], label: string) => {
    const found = indices?.find((i) => i.code === code);
    return found?.changeRate == null ? null : `${label} ${formatChangeRate(found.changeRate)}`;
  };
  const moves = [index('COMP', '나스닥'), index('SPX', 'S&P 500')].filter((part) => part !== null);
  const us = (quotes ?? []).filter((q) => marketOf(q.symbol) === 'US' && q.changeRate !== null);
  const usText = [
    moves.length > 0 ? `${moves.join(', ')}.` : null,
    us.length > 0 ? `미국 관심 종목 ${us.length}개 중 ${us.filter((q) => (q.changeRate ?? 0) > 0).length}개가 올랐습니다.` : null,
  ].filter((part) => part !== null);
  if (usText.length > 0) lines.push({ label: '미국 장', text: usText.join(' ') });

  const todays = [
    ...(events ?? []).filter((e) => e.date === today).map(stockEventText),
    ...marketEvents(today, today).map(marketEventText),
  ];
  lines.push({ label: '오늘 일정', text: todays.length === 0 ? '잡힌 일정이 없습니다.' : `${todays.join(', ')}.` });

  if (recent !== null) {
    const latest = recent.items[0];
    if (latest !== undefined) {
      const filings = recent.items.filter((i) => i.filing !== null).length;
      const reports = recent.items.reduce((sum, i) => sum + i.changes, 0);
      const counts = [filings > 0 ? `공시 ${filings}건` : null, reports > 0 ? `리포트 ${reports}건` : null].filter((part) => part !== null).join(', ');
      lines.push({ label: '새 자료', text: `지난 7일 동안 ${counts}이 들어왔고, 가장 최근은 ${recentFilingText(latest)}입니다.` });
    } else if (recent.dart || recent.consensus) {
      lines.push({ label: '새 자료', text: '지난 7일 동안 들어온 공시·리포트가 없습니다.' });
    }
  }

  if (alerts !== null || near !== null) {
    const fired = (alerts ?? []).filter((a) => a.firedAt !== null && now.getTime() - Date.parse(a.firedAt) < FIRED_WITHIN_MS);
    const waiting = alerts?.filter((a) => a.armed).length;
    const counts = [waiting === undefined ? null : `대기 ${waiting}건`, near === null ? null : `가설 근접 ${near.length}건`]
      .filter((part) => part !== null).join(', ');
    const text = [
      fired.length > 0 ? `${fired.map((a) => `${a.name} ${alertConditionText(a)}`).join(', ')} 알림이 울렸습니다.` : null,
      `${counts}.`,
    ].filter((part) => part !== null).join(' ');
    lines.push({ label: '알림', text });
  }
  return lines;
}
