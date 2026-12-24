// Market calendar computed in the browser: official FOMC, CPI and MSCI review dates plus rule-based
// option expiries, KOSPI 200 regular reviews and Korean export statistics. No upstream source; extend the
// tables each year (internal/stocks/market_schedule.go keeps the same tables for the weekly review).
// Per-symbol events (earnings, dividends, lock-ups) come from the server and join as category 'mine'
// (stockEvents.ts). Exchange closures, special hours and the auto-trading ETFs' projected distribution
// ex-dates are the server's (GET /api/stocks/market-calendar, the calendar its order sessions use) on the
// dates it covers, the tables below elsewhere.
import { caches } from '../lib/cache.ts';
import type { MarketCalendar } from './model.ts';

export type MarketEventCategory = 'economy' | 'flow' | 'closure' | 'mine';
export type MarketEventKind =
  | 'fomc' | 'cpi' | 'option-expiry' | 'index-review' | 'exports' | 'closure' | 'earnings' | 'dividend' | 'lockup' | 'distribution';

export interface MarketEvent {
  id: string;
  /** Korean (KST) calendar date, YYYY-MM-DD; per-symbol events keep their market's local date. */
  date: string;
  /** KST time HH:MM, null when the source publishes no fixed time. */
  time: string | null;
  kind: MarketEventKind;
  category: MarketEventCategory;
  region: 'KR' | 'US';
  title: string;
  detail: string;
  /** The symbol of a per-symbol event. */
  symbol?: string;
  /** Projected rather than announced. */
  estimated?: boolean;
}

/** Last date every table below covers. Events after it are not listed. */
export const SCHEDULE_COVERAGE_END = '2027-12-31';

// federalreserve.gov press releases 2025-09-05 (2026) and 2026-11-12 (revised 2027). Second day of each meeting.
const FOMC_DECISION_DAYS = [
  '2026-01-28', '2026-03-18', '2026-04-29', '2026-06-17', '2026-07-29', '2026-09-16', '2026-10-28', '2026-12-09',
  '2027-01-27', '2027-03-17', '2027-04-28', '2027-06-09', '2027-07-28', '2027-09-15', '2027-11-17',
];
// The 2027-10-26..27 meeting is a strategy discussion with no policy decision.
const FOMC_STRATEGY_DAYS = ['2027-10-27'];

// bls.gov/schedule/news_release/cpi.htm, 08:30 ET. Key: release date, value: reference month.
const CPI_RELEASES: readonly (readonly [string, string])[] = [
  ['2026-11-10', '2026-10'], ['2026-12-10', '2026-11'], ['2027-01-13', '2026-12'], ['2027-02-11', '2027-01'],
  ['2027-03-10', '2027-02'], ['2027-04-13', '2027-03'], ['2027-05-12', '2027-04'], ['2027-06-10', '2027-05'],
  ['2027-07-14', '2027-06'], ['2027-08-11', '2027-07'], ['2027-09-14', '2027-08'], ['2027-10-14', '2027-09'],
  ['2027-11-10', '2027-10'], ['2027-12-10', '2027-11'],
];

// MSCI's regular index reviews as MSCI published them on 2026-11-11: review month, announcement date,
// effective date. The changes go in at the close of the last trading day before the effective date.
const MSCI_REVIEWS: readonly (readonly [string, string, string])[] = [
  ['2027-02', '2027-02-09', '2027-03-01'], ['2027-05', '2027-05-10', '2027-05-28'],
  ['2027-08', '2027-08-12', '2027-09-01'], ['2027-11', '2027-11-11', '2027-12-01'],
  ['2028-02', '2028-02-10', '2028-03-01'], ['2028-05', '2028-05-11', '2028-06-01'],
  ['2028-08', '2028-08-14', '2028-09-01'], ['2028-11', '2028-11-13', '2028-12-01'],
];

// KRX closed weekdays from 2026-11 (public holidays, substitute holidays, year-end close), as in
// internal/shared/calendar.go; used before the server's calendar has loaded and outside its dates.
const KRX_HOLIDAYS: readonly string[] = [
  '2026-12-25', '2026-12-31',
  '2027-01-01', '2027-02-08', '2027-02-09', '2027-03-01', '2027-05-03', '2027-05-05', '2027-05-13', '2027-07-19',
  '2027-08-16', '2027-09-14', '2027-09-15', '2027-09-16', '2027-10-04', '2027-10-11', '2027-12-27', '2027-12-31',
];

// NYSE closed weekdays from 2026-11.
const NYSE_HOLIDAYS: readonly string[] = [
  '2026-11-26', '2026-12-25',
  '2027-01-01', '2027-01-18', '2027-02-15', '2027-03-26', '2027-05-31', '2027-06-18', '2027-07-05',
  '2027-09-06', '2027-11-25', '2027-12-24',
];

function pad(n: number): string {
  return String(n).padStart(2, '0');
}

function ymd(year: number, month: number, day: number): string {
  return `${year}-${pad(month)}-${pad(day)}`;
}

/** Date arithmetic on YYYY-MM-DD strings in UTC so the host time zone never matters. */
export function addDays(date: string, days: number): string {
  const t = new Date(`${date}T00:00:00Z`);
  t.setUTCDate(t.getUTCDate() + days);
  return t.toISOString().slice(0, 10);
}

function weekday(date: string): number {
  return new Date(`${date}T00:00:00Z`).getUTCDay();
}

function nthWeekday(year: number, month: number, dow: number, n: number): string {
  const first = weekday(ymd(year, month, 1));
  return ymd(year, month, 1 + ((dow - first + 7) % 7) + (n - 1) * 7);
}

type Market = 'KR' | 'US';

/** Regular session minutes after local midnight; a KRX close is the end of the closing auction. */
const SESSION_MINUTES: Readonly<Record<Market, readonly [number, number]>> = { KR: [9 * 60, 15 * 60 + 30], US: [9 * 60 + 30, 16 * 60] };
const STATIC_CLOSED: Readonly<Record<Market, ReadonlySet<string>>> = { KR: new Set(KRX_HOLIDAYS), US: new Set(NYSE_HOLIDAYS) };

interface ServerDays {
  from: string;
  to: string;
  /** Closed weekdays and the holiday's name (null when the server has none). */
  closed: ReadonlyMap<string, string | null>;
  hours: ReadonlyMap<string, readonly [number, number]>;
}

function minutesOf(clock: string): number {
  return Number(clock.slice(0, 2)) * 60 + Number(clock.slice(3, 5));
}

let serverMemo: { data: MarketCalendar | null; days: Partial<Record<Market, ServerDays>> } = { data: null, days: {} };

/** The server's calendar of a market, when it has loaded. */
function serverDays(market: Market): ServerDays | undefined {
  const data = caches.stocksCalendar.get().data;
  if (data !== serverMemo.data) {
    const days: Partial<Record<Market, ServerDays>> = {};
    for (const m of data?.markets ?? []) {
      days[m.market] = {
        from: m.from, to: m.to, closed: new Map(m.closed.map((c) => [c.date, c.name] as const)),
        hours: new Map(m.hours.map((h) => [h.date, [minutesOf(h.open), minutesOf(h.close)] as const])),
      };
    }
    serverMemo = { data, days };
  }
  return serverMemo.days[market];
}

/** A weekday the market trades on: the server's answer on the dates it covers, the tables above elsewhere. */
function isOpen(date: string, market: Market): boolean {
  const dow = weekday(date);
  if (dow === 0 || dow === 6) return false;
  const server = serverDays(market);
  if (server !== undefined && date >= server.from && date <= server.to) return !server.closed.has(date);
  return !STATIC_CLOSED[market].has(date);
}

/**
 * Why a weekday is closed: the holiday's name, null for a closure without one (the tables below, a closure
 * only the broker's calendar has); undefined on a weekend or a trading day.
 */
function holidayOf(date: string, market: Market): string | null | undefined {
  const dow = weekday(date);
  if (dow === 0 || dow === 6) return undefined;
  const server = serverDays(market);
  if (server !== undefined && date >= server.from && date <= server.to) return server.closed.get(date);
  return STATIC_CLOSED[market].has(date) ? null : undefined;
}

/** The regular session of a trading day in market minutes: special hours (a late open, an early close) where the server has them. */
function sessionMinutes(date: string, market: Market): readonly [number, number] {
  return serverDays(market)?.hours.get(date) ?? SESSION_MINUTES[market];
}

function previousOpen(date: string, market: Market): string {
  let d = date;
  while (!isOpen(d, market)) d = addDays(d, -1);
  return d;
}

function nextOpen(date: string, market: Market): string {
  let d = date;
  while (!isOpen(d, market)) d = addDays(d, 1);
  return d;
}

/** The date `sessions` open days after `date` on the market's calendar (weekends and holidays closed). */
export function addSessions(date: string, sessions: number, market: Market): string {
  let d = date;
  for (let n = 0; n < sessions; n++) d = nextOpen(addDays(d, 1), market);
  return d;
}

/** US daylight saving: second Sunday of March through the first Sunday of November. */
function usDst(date: string): boolean {
  const year = Number(date.slice(0, 4));
  return date >= nthWeekday(year, 3, 0, 2) && date < nthWeekday(year, 11, 0, 1);
}

/** Converts a New York wall-clock time to the KST date and time. */
export function easternToKst(date: string, hour: number, minute: number): { date: string; time: string } {
  const kstHour = hour + (usDst(date) ? 13 : 14);
  return { date: addDays(date, Math.floor(kstHour / 24)), time: `${pad(kstHour % 24)}:${pad(minute)}` };
}

/** The wall-clock date and minute of the day `offsetHours` from UTC. */
function wallClock(now: Date, offsetHours: number): { date: string; minutes: number } {
  const t = new Date(now.getTime() + offsetHours * 3600_000);
  return { date: t.toISOString().slice(0, 10), minutes: t.getUTCHours() * 60 + t.getUTCMinutes() };
}

/**
 * Whether a regular session is open at `now`: KRX 09:00–15:30 Seoul or NYSE 09:30–16:00 New York, on
 * the days the market calendar keeps open, moved on days of special hours.
 */
export function regularSessionOpen(now: Date): boolean {
  return marketSession('KR', now).open || marketSession('US', now).open;
}

/** A market's regular session at some moment: whether it is open, and when it closes (open) or next opens (closed). */
export interface MarketSession {
  open: boolean;
  /** Epoch ms of the close of the open session, or of the next open. */
  next: number;
}

/** The market's wall clock at `now`: Seoul, or New York with its daylight saving. */
function marketClock(market: 'KR' | 'US', now: Date): { date: string; minutes: number } {
  if (market === 'KR') return wallClock(now, 9);
  const winter = wallClock(now, -5);
  return usDst(winter.date) ? wallClock(now, -4) : winter;
}

/** Epoch ms of a minute of the day on a market's wall-clock date. */
function marketTime(market: 'KR' | 'US', date: string, minutes: number): number {
  const offset = market === 'KR' ? 9 : usDst(date) ? -4 : -5;
  return Date.parse(`${date}T00:00:00Z`) + (minutes - offset * 60) * 60_000;
}

/** The regular session of KRX (09:00–15:30 Seoul) or NYSE (09:30–16:00 New York) at `now`, moved on days of special hours. */
export function marketSession(market: Market, now: Date): MarketSession {
  const clock = marketClock(market, now);
  const tradingDay = isOpen(clock.date, market);
  const [start, end] = sessionMinutes(clock.date, market);
  if (tradingDay && clock.minutes >= start && clock.minutes < end) return { open: true, next: marketTime(market, clock.date, end) };
  const day = tradingDay && clock.minutes < start ? clock.date : nextOpen(addDays(clock.date, 1), market);
  return { open: false, next: marketTime(market, day, sessionMinutes(day, market)[0]) };
}

const WEEKDAYS = ['일', '월', '화', '수', '목', '금', '토'];

/** A moment in Seoul time: "23:30" later today, "내일 09:00", or "12/8(월) 09:00". */
function seoulWhen(epochMs: number, now: Date): string {
  const at = new Date(epochMs + 9 * 3600_000);
  const time = `${pad(at.getUTCHours())}:${pad(at.getUTCMinutes())}`;
  const date = at.toISOString().slice(0, 10);
  const today = kstToday(now);
  if (date === today) return time;
  if (date === addDays(today, 1)) return `내일 ${time}`;
  return `${at.getUTCMonth() + 1}/${at.getUTCDate()}(${WEEKDAYS[at.getUTCDay()]}) ${time}`;
}

/** Whole minutes from `now` to `epochMs`, rounded up: "58분", "6시간 30분", "2일 15시간". */
function durationText(epochMs: number, now: Date): string {
  const left = Math.max(0, Math.ceil((epochMs - now.getTime()) / 60_000));
  const days = Math.floor(left / 1440);
  const hours = Math.floor((left % 1440) / 60);
  const minutes = left % 60;
  if (days > 0) return hours > 0 ? `${days}일 ${hours}시간` : `${days}일`;
  if (hours > 0) return minutes > 0 ? `${hours}시간 ${minutes}분` : `${hours}시간`;
  return `${minutes}분`;
}

/**
 * The session in Seoul time: "15:30 마감 · 58분 남음" while open; "23:30 개장" later today, "내일 09:00 개장",
 * or "12/8(월) 09:00 개장" while closed.
 */
export function marketSessionText(session: MarketSession, now: Date): string {
  const when = seoulWhen(session.next, now);
  return session.open ? `${when} 마감 · ${durationText(session.next, now)} 남음` : `${when} 개장`;
}

/** The venues of the market hours row: KRX and NXT trade on the Korean calendar, Nasdaq and NYSE on the US one. */
export type Venue = 'KRX' | 'NXT' | 'NASDAQ' | 'NYSE';
const VENUE_MARKET: Readonly<Record<Venue, Market>> = { KRX: 'KR', NXT: 'KR', NASDAQ: 'US', NYSE: 'US' };

export type VenuePhase = 'pre' | 'regular' | 'after';

interface VenueSegment {
  phase: VenuePhase;
  label: string;
  /** Market minutes after local midnight. */
  start: number;
  end: number;
}

const NXT_PRE: readonly [number, number] = [8 * 60, 8 * 60 + 50];
const NXT_AFTER_END = 20 * 60;
const KRX_USUAL_OPEN = SESSION_MINUTES.KR[0];

/**
 * A venue's trading sessions on a day its market trades, in market minutes, laid on that day's regular
 * session (special hours included), so a late open or an early close moves them as the exchanges do:
 * - KRX: 장전 시간외 from 30 minutes before the open (the opening auction's book and the pre-market
 *   closing-price trade), the regular session, 장후 시간외 from 10 to 150 minutes after the close (the
 *   closing-price trade, then the single-price session): 08:30–09:00, 09:00–15:30, 15:40–18:00.
 * - NXT: 프리마켓 08:00–08:50 only on a day KRX opens at 09:00 (none on a late open), 메인마켓 from the open
 *   to the start of the KRX closing auction (close − 10), 애프터마켓 from 10 minutes after the KRX close
 *   (never before 15:40) to 20:00.
 * - Nasdaq, NYSE: pre-market 04:00 to the open, the regular session, after-hours for four hours from the
 *   close (16:00–20:00, 13:00–17:00 on an early close), New York time.
 */
function venueSegments(venue: Venue, date: string): readonly [VenueSegment, ...VenueSegment[]] {
  const [open, close] = sessionMinutes(date, VENUE_MARKET[venue]);
  switch (venue) {
    case 'KRX':
      return [
        { phase: 'pre', label: '장전 시간외', start: open - 30, end: open },
        { phase: 'regular', label: '정규장', start: open, end: close },
        { phase: 'after', label: '장후 시간외', start: close + 10, end: close + 150 },
      ];
    case 'NXT': {
      const main: VenueSegment = { phase: 'regular', label: '메인마켓', start: open, end: close - 10 };
      const after: VenueSegment = { phase: 'after', label: '애프터마켓', start: Math.max(close + 10, 15 * 60 + 40), end: NXT_AFTER_END };
      return open === KRX_USUAL_OPEN ? [{ phase: 'pre', label: '프리마켓', start: NXT_PRE[0], end: NXT_PRE[1] }, main, after] : [main, after];
    }
    case 'NASDAQ':
    case 'NYSE':
      return [
        { phase: 'pre', label: '프리마켓', start: 4 * 60, end: open },
        { phase: 'regular', label: '정규장', start: open, end: close },
        { phase: 'after', label: '애프터마켓', start: close, end: close + 240 },
      ];
  }
}

/** A venue at some moment: the session it is in (null when closed) and the next change. */
export interface VenueStatus {
  phase: VenuePhase | null;
  /** '정규장', '프리마켓' … while open; '닫힘', '휴장', '휴장(성탄절)' while closed. */
  label: string;
  /** Epoch ms of the end of the open session, or of the start of the next one. */
  next: number;
  /** The session that starts at `next`; null while open. */
  nextLabel: string | null;
}

/** Where a venue is at `now` on its market's calendar: in a session, or closed until the next one. */
export function venueStatus(venue: Venue, now: Date): VenueStatus {
  const market = VENUE_MARKET[venue];
  const clock = marketClock(market, now);
  if (isOpen(clock.date, market)) {
    for (const s of venueSegments(venue, clock.date)) {
      if (clock.minutes < s.start) return { phase: null, label: '닫힘', next: marketTime(market, clock.date, s.start), nextLabel: s.label };
      if (clock.minutes < s.end) return { phase: s.phase, label: s.label, next: marketTime(market, clock.date, s.end), nextLabel: null };
    }
  }
  const day = nextOpen(addDays(clock.date, 1), market);
  const first = venueSegments(venue, day)[0];
  const holiday = holidayOf(clock.date, market);
  const label = holiday === undefined ? '닫힘' : holiday === null ? '휴장' : `휴장(${holiday})`;
  return { phase: null, label, next: marketTime(market, day, first.start), nextLabel: first.label };
}

/** "정규장 · 2시간 13분 남음" while open, "휴장(성탄절) · 장전 시간외까지 2일 15시간" while closed. */
export function venueStatusText(status: VenueStatus, now: Date): string {
  const left = durationText(status.next, now);
  return status.nextLabel === null ? `${status.label} · ${left} 남음` : `${status.label} · ${status.nextLabel}까지 ${left}`;
}

/** The next change in Seoul time: "15:30 정규장 끝", "내일 08:30 장전 시간외 시작". */
export function venueStatusWhen(status: VenueStatus, now: Date): string {
  const when = seoulWhen(status.next, now);
  return status.nextLabel === null ? `${when} ${status.label} 끝` : `${when} ${status.nextLabel} 시작`;
}

/** Today's date in Korea. */
export function kstToday(now: Date): string {
  return new Date(now.getTime() + 9 * 3600_000).toISOString().slice(0, 10);
}

/** Whole days from `today` to `date`; both YYYY-MM-DD. */
export function daysUntil(today: string, date: string): number {
  return Math.round((Date.parse(`${date}T00:00:00Z`) - Date.parse(`${today}T00:00:00Z`)) / 86_400_000);
}

export function ddayLabel(today: string, date: string): string {
  const days = daysUntil(today, date);
  return days === 0 ? 'D-day' : days > 0 ? `D-${days}` : `D+${-days}`;
}

function fomcEvents(): MarketEvent[] {
  const decisions = FOMC_DECISION_DAYS.map((day): MarketEvent => {
    const at = easternToKst(day, 14, 0);
    return {
      id: `fomc-${day}`, date: at.date, time: at.time, kind: 'fomc', category: 'economy', region: 'US',
      title: 'FOMC 금리 결정', detail: `미국 연준 통화정책 발표 (현지 ${day.slice(5).replace('-', '/')} 14:00)`,
    };
  });
  const strategy = FOMC_STRATEGY_DAYS.map((day): MarketEvent => ({
    id: `fomc-${day}`, date: day, time: null, kind: 'fomc', category: 'economy', region: 'US',
    title: 'FOMC 회의 (금리 결정 없음)', detail: '통화정책 전략 논의 회의 (현지 날짜)',
  }));
  return [...decisions, ...strategy];
}

function cpiEvents(): MarketEvent[] {
  return CPI_RELEASES.map(([day, ref]) => {
    const at = easternToKst(day, 8, 30);
    return {
      id: `cpi-${day}`, date: at.date, time: at.time, kind: 'cpi', category: 'economy', region: 'US',
      title: '미국 CPI', detail: `${Number(ref.slice(5))}월 소비자물가 발표`,
    };
  });
}

/**
 * MSCI's quarterly reviews: the announcement on its New York date and the KRX close before the
 * effective date, when index funds trade the changes.
 */
function msciEvents(): MarketEvent[] {
  return MSCI_REVIEWS.flatMap(([review, announced, effective]): MarketEvent[] => {
    const month = Number(review.slice(5));
    const close = previousOpen(addDays(effective, -1), 'KR');
    return [
      {
        id: `msci-announce-${review}`, date: announced, time: null, kind: 'index-review', category: 'flow', region: 'US',
        title: `MSCI ${month}월 리뷰 발표`, detail: '편입·편출 종목 발표 (현지 날짜, 한국은 다음 날 아침)',
      },
      {
        id: `msci-close-${review}`, date: close, time: null, kind: 'index-review', category: 'flow', region: 'KR',
        title: `MSCI ${month}월 리뷰 종가 반영`,
        detail: `추종 자금이 이날 종가에 사고팖 · ${Number(effective.slice(5, 7))}/${Number(effective.slice(8, 10))} 적용`,
      },
    ];
  });
}

function monthlyEvents(year: number, month: number): MarketEvent[] {
  const quarter = month % 3 === 0;
  const kr = previousOpen(nthWeekday(year, month, 4, 2), 'KR');
  // The KOSPI 200 regular review applies the trading day after the June and December expiry, so index
  // funds trade it at the expiry's close; KRX announces the changes by notice, usually 2–3 weeks before.
  const applied = nextOpen(addDays(kr, 1), 'KR');
  const kospi200: MarketEvent[] = month === 6 || month === 12 ? [{
    id: `kospi200-review-${kr}`, date: kr, time: null, kind: 'index-review', category: 'flow', region: 'KR',
    title: '코스피200 정기변경 종가 반영',
    detail: `추종 자금이 이날 종가에 사고팖 · ${Number(applied.slice(5, 7))}/${Number(applied.slice(8, 10))} 적용`,
  }] : [];
  const us = previousOpen(nthWeekday(year, month, 5, 3), 'US');
  const previousMonth = month === 1 ? 12 : month - 1;
  const tenDay = nextOpen(ymd(year, month, 11), 'KR');
  const twentyDay = nextOpen(ymd(year, month, 21), 'KR');
  return [
    {
      id: `kr-expiry-${kr}`, date: kr, time: null, kind: 'option-expiry', category: 'flow', region: 'KR',
      title: quarter ? '국내 선물·옵션 동시만기' : '국내 옵션 만기',
      detail: quarter ? '코스피200 선물·옵션 분기 동시만기' : '코스피200 옵션 월물 만기',
    },
    {
      id: `us-expiry-${us}`, date: us, time: null, kind: 'option-expiry', category: 'flow', region: 'US',
      title: quarter ? '미국 트리플 위칭' : '미국 옵션 만기',
      detail: quarter ? '주가지수 선물·옵션, 개별 옵션 분기 동시만기 (현지 날짜)' : '월물 옵션 만기 (현지 날짜)',
    },
    {
      id: `kr-exports-month-${year}-${month}`, date: ymd(year, month, 1), time: null, kind: 'exports',
      category: 'economy', region: 'KR', title: '한국 월간 수출입', detail: `${previousMonth}월 수출입 동향 (산업통상자원부)`,
    },
    {
      id: `kr-exports-10-${year}-${month}`, date: tenDay, time: null, kind: 'exports', category: 'economy', region: 'KR',
      title: '한국 10일 수출', detail: `${month}월 1~10일 수출입 현황 (관세청)`,
    },
    {
      id: `kr-exports-20-${year}-${month}`, date: twentyDay, time: null, kind: 'exports', category: 'economy', region: 'KR',
      title: '한국 20일 수출', detail: `${month}월 1~20일 수출입 현황 (관세청)`,
    },
    ...kospi200,
  ];
}

/**
 * The rows of a list of at most `limit`, in date order. A watched stock's earnings take their place first,
 * the rest fill it by date, so a run of closures never pushes an earnings date out; closures and special
 * hours of one date are one row. `hidden` counts the rows left out.
 */
export function upcomingRows(events: readonly MarketEvent[], limit: number): { shown: MarketEvent[]; hidden: number } {
  const rows: MarketEvent[] = [];
  const closures = new Map<string, number>();
  for (const e of [...events].sort((a, b) =>
    a.date.localeCompare(b.date) || (a.time ?? '').localeCompare(b.time ?? '') || a.id.localeCompare(b.id))) {
    const at = e.category === 'closure' ? closures.get(e.date) : undefined;
    const same = at === undefined ? undefined : rows[at];
    if (at !== undefined && same !== undefined) {
      rows[at] = { ...same, title: `${same.title}, ${e.title}`, detail: `${same.detail} / ${e.detail}` };
      continue;
    }
    if (e.category === 'closure') closures.set(e.date, rows.length);
    rows.push(e);
  }
  const earnings = rows.filter((e) => e.kind === 'earnings').slice(0, limit);
  const rest = rows.filter((e) => e.kind !== 'earnings').slice(0, limit - earnings.length);
  const kept = new Set([...earnings, ...rest]);
  return { shown: rows.filter((e) => kept.has(e)), hidden: rows.length - kept.size };
}

const MARKET_NAME: Readonly<Record<Market, string>> = { KR: '국내', US: '미국' };

/**
 * The weekdays an exchange is closed and the days its regular session moves, from `from` through `to` on
 * the market's local dates: the calendar the order sessions and the weekly review use. Both exchanges
 * closed on one date are one event.
 */
function closureEvents(from: string, to: string): MarketEvent[] {
  const events: MarketEvent[] = [];
  for (let date = from; date <= to; date = addDays(date, 1)) {
    const closed = (['KR', 'US'] as const).filter((market) => holidayOf(date, market) !== undefined);
    if (closed.length > 0) {
      const names = new Set(closed.map((market) => holidayOf(date, market)).filter((name) => name != null));
      events.push({
        id: `closure-${date}`, date, time: null, kind: 'closure', category: 'closure', region: closed[0] ?? 'KR',
        title: `${closed.map((market) => MARKET_NAME[market]).join('·')} 증시 휴장`,
        detail: `${[...names].join(', ') || '거래소 휴장'}${closed.includes('US') ? ' (현지 날짜)' : ''}`,
      });
    }
    for (const market of ['KR', 'US'] as const) {
      const hours = isOpen(date, market) ? serverDays(market)?.hours.get(date) : undefined;
      if (hours === undefined) continue;
      const [open, close] = hours;
      const clock = (minutes: number) => `${pad(Math.floor(minutes / 60))}:${pad(minutes % 60)}`;
      const [usualOpen, usualClose] = SESSION_MINUTES[market];
      const change = open === usualOpen ? `${clock(close)} ${close < usualClose ? '조기 폐장' : '늦은 폐장'}`
        : close === usualClose ? `${clock(open)} ${open > usualOpen ? '늦게 개장' : '이른 개장'}`
        : `${clock(open)}~${clock(close)} 정규장`;
      const seoul = market === 'US' ? easternToKst(date, Math.floor(close / 60), close % 60) : null;
      events.push({
        id: `hours-${market}-${date}`, date, time: null, kind: 'closure', category: 'closure', region: market,
        title: `${MARKET_NAME[market]} 증시 ${change}${market === 'US' ? '(현지)' : ''}`,
        detail: seoul === null ? `정규장 ${clock(open)}~${clock(close)}`
          : `한국 시간 ${Number(seoul.date.slice(5, 7))}/${Number(seoul.date.slice(8, 10))} ${seoul.time} 마감 (현지 날짜)`,
      });
    }
  }
  return events;
}

/** The server's stored market events: the auto-trading ETFs' projected distribution ex-dates. */
function serverEvents(): MarketEvent[] {
  return (caches.stocksCalendar.get().data?.events ?? []).map((e): MarketEvent => ({
    id: `${e.kind}-${e.market}-${e.symbol}-${e.date}`, date: e.date, time: null, kind: 'distribution', category: 'mine',
    region: e.market, title: e.title, detail: e.detail, symbol: e.symbol, estimated: e.estimated,
  }));
}

/** Events from `today` through `until` (inclusive, capped at the coverage end), by date then time. */
export function marketEvents(today: string, until: string): MarketEvent[] {
  const last = until < SCHEDULE_COVERAGE_END ? until : SCHEDULE_COVERAGE_END;
  const events = [...fomcEvents(), ...cpiEvents(), ...msciEvents(), ...closureEvents(today, last), ...serverEvents()];
  for (let k = Number(today.slice(0, 4)) * 12 + Number(today.slice(5, 7)) - 1; ymd(Math.floor(k / 12), (k % 12) + 1, 1) <= last; k++) {
    events.push(...monthlyEvents(Math.floor(k / 12), (k % 12) + 1));
  }
  return events
    .filter((e) => e.date >= today && e.date <= last)
    .sort((a, b) => a.date.localeCompare(b.date) || (a.time ?? '').localeCompare(b.time ?? '') || a.id.localeCompare(b.id));
}
