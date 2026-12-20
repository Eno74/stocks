// The 공시·리포트 tab's feed: the filings, broker reports, consensus moves and news of the watchlist as
// one list of entries, newest first, with its filters, the mark of a new entry and the price around one.
import { OPINION_LABELS } from './consensus.ts';
import { DISCLOSURE_KINDS } from './disclosures.ts';
import { daysUntil, kstToday } from './marketSchedule.ts';
import type {
  ConsensusChange,
  RecentFiling,
  StockCandle,
  StockConsensus,
  StockCurrency,
  StockDisclosure,
  StockDisclosureKind,
  StockFilingDigest,
  StockNewsItem,
} from './model.ts';
import { formatPrice } from './stocks.ts';

export type FeedKind = 'filing' | 'report' | 'consensus' | 'news';

/**
 * One entry of the feed. `date` is a filing's market-local date and the Seoul date of the rest; `at` the
 * RFC 3339 time when the source gives one. A report is one broker's moves on one date (`broker`, `changes`),
 * a consensus entry the moves of the consensus itself on one date.
 */
export interface FeedItem {
  key: string;
  symbol: string;
  kind: FeedKind;
  date: string;
  at: string | null;
  title: string;
  filing: StockDisclosure | null;
  broker: string | null;
  changes: ConsensusChange[];
  news: StockNewsItem | null;
}

export const FEED_KIND_LABELS: Readonly<Record<FeedKind, string>> = {
  filing: '공시',
  report: '리포트',
  consensus: '컨센서스',
  news: '뉴스',
};

/** The kind filter: everything, one kind of entry, or one kind of filing. */
export type FeedFilter = 'all' | FeedKind | StockDisclosureKind;

/** The kind filter's options in order; `nested` ones narrow the filings. */
export const FEED_FILTERS: readonly { id: FeedFilter; label: string; nested?: boolean }[] = [
  { id: 'all', label: '전체' },
  { id: 'filing', label: '공시' },
  ...DISCLOSURE_KINDS.map(({ kind, label }) => ({ id: kind, label, nested: true })),
  { id: 'report', label: '증권사 리포트' },
  { id: 'consensus', label: '컨센서스 변경' },
  { id: 'news', label: '뉴스' },
];

/** The periods of the list in calendar days, today included. */
export const FEED_PERIODS: readonly { days: number; label: string }[] = [
  { days: 7, label: '1주' },
  { days: 30, label: '1개월' },
  { days: 90, label: '3개월' },
];

/** A filing or report of this many days, today included, is new: the window of the home tab's 새 공시·리포트. */
export const NEW_DAYS = 7;

/** The key of an entry in the tab's hash; unique across the watchlist. */
export function feedKey(kind: FeedKind, symbol: string, id: string): string {
  return `${kind}:${symbol}:${id}`;
}

/** The entry a row of the home tab's 새 공시·리포트 stands for: a filing, or the first broker's report of its date. */
export function recentFilingKey(item: RecentFiling): string {
  return item.filing !== null
    ? feedKey('filing', item.symbol, item.filing.id)
    : feedKey('report', item.symbol, `${item.date}:${item.report.broker ?? ''}`);
}

/**
 * The filed entries of a timeline up to today: projected and announced releases (Alpha Vantage's
 * calendar) are dates on the schedule, not documents.
 */
export function filingEntries(symbol: string, items: readonly StockDisclosure[], today: string): FeedItem[] {
  return items
    .filter((d) => !d.estimated && d.source !== 'alphavantage' && d.date <= today)
    .map((d) => ({
      key: feedKey('filing', symbol, d.id),
      symbol,
      kind: 'filing',
      date: d.date,
      at: d.at,
      title: d.title,
      filing: d,
      broker: null,
      changes: [],
      news: null,
    }));
}

/** "목표주가 26,000원에서 28,000원", "투자의견 중립에서 매수"; the consensus' own moves say so. */
export function consensusMoveText(change: ConsensusChange, currency: StockCurrency): string {
  if (change.field === 'opinion') {
    return `${change.broker === null ? '컨센서스 의견' : '투자의견'} ${OPINION_LABELS[change.from]}에서 ${OPINION_LABELS[change.to]}`;
  }
  const label = change.field === 'eps' ? '12개월 EPS 추정치' : change.broker === null ? '평균 목표주가' : '목표주가';
  return `${label} ${formatPrice(change.from, currency)}에서 ${formatPrice(change.to, currency)}`;
}

/** The consensus moves as entries: one per broker and date (a report), and one per date for the consensus itself. */
export function consensusEntries(symbol: string, data: StockConsensus): FeedItem[] {
  const groups = new Map<string, ConsensusChange[]>();
  for (const change of data.changes) {
    const id = change.broker === null ? change.date : `${change.date}:${change.broker}`;
    const list = groups.get(id);
    if (list === undefined) groups.set(id, [change]);
    else list.push(change);
  }
  return [...groups].map(([id, changes]) => {
    const first = changes[0] as ConsensusChange;
    const kind = first.broker === null ? 'consensus' : 'report';
    return {
      key: feedKey(kind, symbol, id),
      symbol,
      kind,
      date: first.date,
      at: null,
      title: changes.map((c) => consensusMoveText(c, data.currency)).join(', '),
      filing: null,
      broker: first.broker,
      changes,
      news: null,
    };
  });
}

/** Headlines as entries, dated in Seoul. */
export function newsEntries(items: readonly StockNewsItem[]): FeedItem[] {
  return items.map((n) => ({
    key: feedKey('news', n.symbol, n.id),
    symbol: n.symbol,
    kind: 'news',
    date: kstToday(new Date(n.at)),
    at: n.at,
    title: n.title,
    filing: null,
    broker: null,
    changes: [],
    news: n,
  }));
}

const KIND_RANK: Readonly<Record<FeedKind, number>> = { filing: 0, report: 1, consensus: 2, news: 3 };

/** Newest first: by date, then time (entries without one last within a day), filings before reports and news. */
export function sortFeed(items: FeedItem[]): FeedItem[] {
  return items.sort((a, b) =>
    b.date.localeCompare(a.date) || (b.at ?? '').localeCompare(a.at ?? '') || KIND_RANK[a.kind] - KIND_RANK[b.kind] ||
    a.key.localeCompare(b.key));
}

export function matchesFilter(item: FeedItem, filter: FeedFilter): boolean {
  if (filter === 'all') return true;
  if (filter in KIND_RANK) return item.kind === filter;
  return item.filing?.kind === filter;
}

/** Within the last `days` calendar days, today included. */
export function withinDays(item: FeedItem, today: string, days: number): boolean {
  return daysUntil(item.date, today) < days;
}

/** A filing or broker report of the last NEW_DAYS days. */
export function isNewItem(item: FeedItem, today: string): boolean {
  return (item.kind === 'filing' || item.kind === 'report') && withinDays(item, today, NEW_DAYS);
}

/** Sorted entries in runs of one date. */
export function byDay(items: readonly FeedItem[]): { date: string; items: FeedItem[] }[] {
  const out: { date: string; items: FeedItem[] }[] = [];
  for (const item of items) {
    const last = out.at(-1);
    if (last?.date === item.date) last.items.push(item);
    else out.push({ date: item.date, items: [item] });
  }
  return out;
}

const WEEKDAYS = ['일', '월', '화', '수', '목', '금', '토'];

/** "12월 18일 금요일", with the year when it is not today's. */
export function dayLabel(date: string, today: string): string {
  const day = new Date(`${date}T00:00:00Z`);
  const text = `${day.getUTCMonth() + 1}월 ${day.getUTCDate()}일 ${WEEKDAYS[day.getUTCDay()]}요일`;
  return date.slice(0, 4) === today.slice(0, 4) ? text : `${date.slice(0, 4)}년 ${text}`;
}

/** The AI summary that read a filing, the newest first. */
export function digestCovering(digests: readonly StockFilingDigest[], filingId: string): StockFilingDigest | null {
  return digests.find((d) => d.filings.some((f) => f.id === filingId)) ?? null;
}

/**
 * Daily candles around a date: up to `before` bars ahead of the first bar on or after it and `after`
 * bars from that one. `at` is that bar's index in `bars`, null when the date is after the last bar
 * (then the window is the newest bars).
 */
export function priceWindow(candles: readonly StockCandle[], date: string, before = 40, after = 20): { bars: StockCandle[]; at: number | null } {
  const index = candles.findIndex((c) => c.date >= date);
  if (index < 0) return { bars: candles.slice(-(before + 1)), at: null };
  const start = Math.max(0, index - before);
  return { bars: candles.slice(start, index + after + 1), at: index - start };
}

/**
 * The move of one bar: its close against the close before (percent) and its volume against the mean of
 * up to 20 bars before it (null with fewer than 5 or no volume); null for the first bar.
 */
export function barMove(bars: readonly StockCandle[], index: number): { date: string; change: number; volumeRatio: number | null } | null {
  const bar = bars[index];
  const previous = bars[index - 1];
  if (bar === undefined || previous === undefined || previous.close <= 0) return null;
  const earlier = bars.slice(Math.max(0, index - 20), index);
  const mean = earlier.reduce((sum, c) => sum + c.volume, 0) / earlier.length;
  return {
    date: bar.date,
    change: (bar.close / previous.close - 1) * 100,
    volumeRatio: earlier.length >= 5 && mean > 0 ? bar.volume / mean : null,
  };
}
