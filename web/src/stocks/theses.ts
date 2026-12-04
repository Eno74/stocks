// Investment theses: labels, the measures of the list and its sort order, and the scorecard's rows.
import { daysUntil, kstToday } from './marketSchedule.ts';
import type { StockThesis, ThesisDirection, ThesisScore, ThesisScorecard, ThesisStatus, ThesisTerm } from './model.ts';
import { formatPrice, marketOf } from './stocks.ts';

export const THESIS_STATUS_LABELS: Readonly<Record<ThesisStatus, string>> = {
  open: '진행 중',
  achieved: '달성',
  expired: '기한 만료',
  canceled: '취소',
};

export const THESIS_DIRECTION_LABELS: Readonly<Record<ThesisDirection, string>> = { up: '상승', down: '하락' };

/**
 * How the thesis stands, in words: the deciding close of an achieved or expired one, the cancel date,
 * or for an open one the newest stored close it is judged on.
 */
export function thesisOutcomeText(t: StockThesis): string {
  const price = (value: number) => formatPrice(value, t.currency);
  switch (t.status) {
    case 'achieved':
      return `${t.resolvedDate ?? ''} 종가 ${t.resolvedPrice === null ? '—' : price(t.resolvedPrice)}에 달성`;
    case 'expired':
      return t.resolvedPrice === null || t.resolvedDate === null
        ? `기한 ${t.deadline}까지 거래일 없이 만료`
        : `${t.resolvedDate} 종가 ${price(t.resolvedPrice)}에서 기한 만료`;
    case 'canceled':
      return t.canceledAt === null ? '취소' : `${kstToday(new Date(t.canceledAt))} 취소`;
    default:
      return t.latest === null ? '일봉이 아직 없습니다' : `${t.latest.date} 종가 ${price(t.latest.close)} 기준`;
  }
}

/** The market-local date of `now` for symbol: Seoul for domestic codes, New York otherwise. */
export function marketToday(symbol: string, now: Date): string {
  const timeZone = marketOf(symbol) === 'KR' ? 'Asia/Seoul' : 'America/New_York';
  return new Intl.DateTimeFormat('en-CA', { timeZone, year: 'numeric', month: '2-digit', day: '2-digit' }).format(now);
}

/** Return from the start price to the newest stored close (ratio, 0.012 = 1.2%); null without a close. */
export function thesisReturn(t: StockThesis): number | null {
  return t.latest === null ? null : t.latest.close / t.startPrice - 1;
}

/** The move from the newest stored close to the target (ratio, + is a rise still needed); null without a close or once decided. */
export function thesisGap(t: StockThesis): number | null {
  return t.status !== 'open' || t.latest === null ? null : t.targetPrice / t.latest.close - 1;
}

/** Calendar days from the symbol's market date at `now` to the deadline of an open thesis; null once decided. */
export function thesisDaysLeft(t: StockThesis, now: Date): number | null {
  return t.status === 'open' ? daysUntil(marketToday(t.symbol, now), t.deadline) : null;
}

/** "12일", "오늘", or "판정 대기" past the deadline before its close is stored; a dash without days. */
export function daysLeftText(days: number | null): string {
  if (days === null) return '—';
  if (days < 0) return '판정 대기';
  return days === 0 ? '오늘' : `${days}일`;
}

export type ThesisSortKey = 'created' | 'status' | 'return' | 'gap' | 'days';

/** List order: newest first (`created`), or one column's; `reversed` flips the column's first order. */
export interface ThesisSort {
  key: ThesisSortKey;
  reversed: boolean;
}

export const NEWEST_FIRST: ThesisSort = { key: 'created', reversed: false };

/** A column's first order then its reverse, then newest first again. */
export function nextThesisSort(current: ThesisSort, key: Exclude<ThesisSortKey, 'created'>): ThesisSort {
  if (current.key !== key) return { key, reversed: false };
  return current.reversed ? NEWEST_FIRST : { key, reversed: true };
}

const STATUS_ORDER: Readonly<Record<ThesisStatus, number>> = { open: 0, achieved: 1, expired: 2, canceled: 3 };

/**
 * The sort value of a column, smaller first in its first order: status open → achieved → expired →
 * canceled, return highest first, gap closest to the target first, days fewest first. Null sorts last.
 */
function sortValue(t: StockThesis, key: ThesisSortKey, now: Date): number | null {
  switch (key) {
    case 'status':
      return STATUS_ORDER[t.status];
    case 'return': {
      const r = thesisReturn(t);
      return r === null ? null : -r;
    }
    case 'gap': {
      const g = thesisGap(t);
      return g === null ? null : Math.abs(g);
    }
    case 'days':
      return thesisDaysLeft(t, now);
    default:
      return null;
  }
}

/**
 * Theses in sort order; `list` comes newest first from the server, which `created` keeps and ties keep.
 * Rows without a value go last either way; `now` dates the days left.
 */
export function sortTheses(list: readonly StockThesis[], sort: ThesisSort, now: Date): StockThesis[] {
  if (sort.key === 'created') return sort.reversed ? [...list].reverse() : [...list];
  const sign = sort.reversed ? -1 : 1;
  return list
    .map((t, i) => ({ t, i, v: sortValue(t, sort.key, now) }))
    .sort((a, b) => {
      if (a.v === null || b.v === null) return a.v === b.v ? a.i - b.i : a.v === null ? 1 : -1;
      return sign * (a.v - b.v) || a.i - b.i;
    })
    .map(({ t }) => t);
}

export const THESIS_TERM_LABELS: Readonly<Record<ThesisTerm, string>> = {
  '1m': '기한 1개월 이내',
  '3m': '기한 1~3개월',
  '6m': '기한 3~6개월',
  '1y': '기한 6개월~1년',
  long: '기한 1년 넘게',
};

/** "58%" of a hit rate (ratio); "—" without one. */
export function hitRateText(rate: number | null): string {
  return rate === null ? '—' : `${Math.round(rate * 100)}%`;
}

export interface ScoreRow {
  key: string;
  label: string;
  score: ThesisScore;
}

/**
 * The scorecard table: the total, the newest decisions when they are fewer than all, then each
 * direction and each term that has a judged thesis.
 */
export function scoreRows(card: ThesisScorecard): ScoreRow[] {
  const rows: ScoreRow[] = [{ key: 'total', label: '전체', score: card.total }];
  if (card.recent.judged < card.total.judged) {
    rows.push({ key: 'recent', label: `최근 ${card.recent.judged}건`, score: card.recent });
  }
  const groups = [
    ...card.directions.map((g) => ({ key: g.key, label: `${THESIS_DIRECTION_LABELS[g.key]} 가설`, score: g })),
    ...card.terms.map((g) => ({ key: g.key, label: THESIS_TERM_LABELS[g.key], score: g })),
  ];
  return rows.concat(groups.filter((r) => r.score.judged > 0));
}
