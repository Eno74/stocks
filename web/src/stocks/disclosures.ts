import type { StockDisclosure, StockDisclosureKind } from './model.ts';
import { CHART_PERIODS, type PeriodId } from './stocks.ts';

/** Filter chips of the timeline, in order. */
export const DISCLOSURE_KINDS: readonly { kind: StockDisclosureKind; label: string }[] = [
  { kind: 'earnings', label: '실적' },
  { kind: 'periodic', label: '정기' },
  { kind: 'current', label: '수시' },
  { kind: 'ownership', label: '지분' },
  { kind: 'other', label: '기타' },
];

/** Shown until the user changes the filter: ownership and other filings are many and rarely move a price. */
export const DEFAULT_DISCLOSURE_KINDS: ReadonlySet<StockDisclosureKind> = new Set(['earnings', 'periodic', 'current']);

export function disclosureKindLabel(kind: StockDisclosureKind): string {
  return DISCLOSURE_KINDS.find((k) => k.kind === kind)?.label ?? kind;
}

/** Filings drawn on the price chart: the shown kinds, past entries only (upcoming releases have no bar yet). */
export function chartMarks(items: readonly StockDisclosure[], kinds: ReadonlySet<StockDisclosureKind>, today: string): StockDisclosure[] {
  return items.filter((d) => kinds.has(d.kind) && !d.estimated && d.date <= today);
}

/** A bar's mark shows its most telling filing: results, then periodic reports, and so on. */
const KIND_ORDER: Readonly<Record<StockDisclosureKind, number>> = { earnings: 0, periodic: 1, current: 2, ownership: 3, other: 4 };

/** The letter on a chart mark: 실 for a results release, 공 for any other filing. */
export function markLetter(kind: StockDisclosureKind): string {
  return kind === 'earnings' ? '실' : '공';
}

/**
 * Filings of each bar by its index in `dates` (oldest first), the most telling kind first and the newest
 * first within a kind; filings before the first bar are left out.
 */
export function marksByBar(dates: readonly string[], marks: readonly StockDisclosure[]): Map<number, StockDisclosure[]> {
  const out = new Map<number, StockDisclosure[]>();
  for (const mark of marks) {
    const index = barIndexOf(dates, mark.date);
    if (index < 0) continue;
    const list = out.get(index);
    if (list === undefined) out.set(index, [mark]);
    else list.push(mark);
  }
  for (const list of out.values()) {
    list.sort((a, b) => KIND_ORDER[a.kind] - KIND_ORDER[b.kind] || b.date.localeCompare(a.date) || (b.at ?? '').localeCompare(a.at ?? ''));
  }
  return out;
}

/**
 * Index of the bar a date falls in: the last bar starting on or before it (daily, weekly and monthly
 * bars are dated by their first trading day), or -1 before the first bar. `dates` is oldest first.
 */
export function barIndexOf(dates: readonly string[], date: string): number {
  let lo = 0;
  let hi = dates.length - 1;
  let found = -1;
  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    if ((dates[mid] ?? '') <= date) {
      found = mid;
      lo = mid + 1;
    } else {
      hi = mid - 1;
    }
  }
  return found;
}

/**
 * The shortest daily chart period that reaches back from the last bar's date to date, or null when even
 * the longest does not. A period spans about 7/5 calendar days per day bar and 7 per week bar.
 */
export function periodReaching(lastDate: string, date: string): PeriodId | null {
  const back = (Date.parse(`${lastDate}T00:00:00Z`) - Date.parse(`${date}T00:00:00Z`)) / 86_400_000;
  for (const period of CHART_PERIODS) {
    const span = period.bars.day !== undefined ? period.bars.day * 7 / 5 : (period.bars.week ?? 0) * 7;
    if (span >= back) return period.id;
  }
  return null;
}

const NEW_YORK_TIME = new Intl.DateTimeFormat('en-GB', {
  timeZone: 'America/New_York',
  hour: '2-digit',
  minute: '2-digit',
  hourCycle: 'h23',
});

/**
 * "2026.11.20", with the New York time when the source gives one: EDGAR dates are New York dates, and
 * the time there tells a release before the open from one after the close.
 */
export function disclosureWhen(d: StockDisclosure): string {
  const date = d.date.replaceAll('-', '.');
  const time = filingTime(d);
  return time === null ? date : `${date} ${time}`;
}

/** "16:05 (뉴욕)" when the source gives the acceptance time (EDGAR); null for a date only (DART). */
export function filingTime(d: StockDisclosure): string | null {
  return d.at === null ? null : `${NEW_YORK_TIME.format(new Date(d.at))} (뉴욕)`;
}
