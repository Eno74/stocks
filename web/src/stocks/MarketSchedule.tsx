import { useState } from 'react';
import { caches } from '../lib/cache.ts';
import {
  addDays,
  ddayLabel,
  kstToday,
  type MarketEvent,
  type MarketEventCategory,
  marketEvents,
  SCHEDULE_COVERAGE_END,
  weekdaysOf,
} from './marketSchedule.ts';
import { attributionOf, sourceNotes, stockScheduleEvents } from './stockEvents.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus } from '../ui/CacheStatus.tsx';

type Filter = 'all' | MarketEventCategory;

const FILTERS: readonly { id: Filter; label: string }[] = [
  { id: 'all', label: '전체' },
  { id: 'mine', label: '내 종목' },
  { id: 'economy', label: '경제' },
  { id: 'flow', label: '수급' },
];

const CATEGORY_LABEL: Record<MarketEventCategory, string> = { economy: '경제', flow: '수급', mine: '내 종목' };
const WEEKDAY = new Intl.DateTimeFormat('ko-KR', { weekday: 'short', timeZone: 'UTC' });

/** "11/28 (토)" from YYYY-MM-DD: short enough for the narrow date column. */
function shortDate(date: string): string {
  const [, month, day] = date.split('-');
  return `${Number(month)}/${Number(day)} (${WEEKDAY.format(new Date(`${date}T00:00:00Z`))})`;
}

/**
 * Rows of a schedule list; shared by the schedule card and the stock tab's own-events card.
 * A narrow stacked column holds D-day, date and time so the title keeps the row's width;
 * title and detail wrap to two lines and the row's tooltip carries the full text.
 */
export function ScheduleList({ events, today, label }: { events: readonly MarketEvent[]; today: string; label: string }) {
  return (
    <ul className="stocks-schedule-list" aria-label={label}>
      {events.map((e) => {
        const detail = `${CATEGORY_LABEL[e.category]} · ${e.detail}`;
        return (
          <li key={e.id} className={`stocks-schedule-item is-${e.category}`} title={`${e.title}\n${detail}`}>
            <span className="stocks-schedule-when">
              <span className="stocks-schedule-dday">{ddayLabel(today, e.date)}</span>
              <span>{shortDate(e.date)}</span>
              {e.time !== null && <span>{e.time}</span>}
            </span>
            <span className="stocks-schedule-what">
              <span className="stocks-schedule-title">{e.title}</span>
              <span className="stocks-sub stocks-schedule-detail">{detail}</span>
            </span>
          </li>
        );
      })}
    </ul>
  );
}

const WEEKDAY_NAMES = ['일', '월', '화', '수', '목', '금', '토'];

/**
 * The home's week strip: Monday to Friday of this week (of the next on a weekend), one column per day with
 * the market and watchlist events, today shaded and past days faint. A watchlist event has a heavy rule.
 * Narrow screens scroll the columns sideways.
 */
export function WeekSchedule() {
  const stockEvents = useCached(caches.stocksEvents);
  const today = kstToday(new Date());
  const days = weekdaysOf(today);
  const first = days[0] as string;
  const last = days[4] as string;
  const events = [...marketEvents(first, last), ...stockScheduleEvents(stockEvents.data?.events ?? [], first, last)]
    .sort((a, b) => (a.time ?? '').localeCompare(b.time ?? '') || a.id.localeCompare(b.id));
  const notes = sourceNotes(stockEvents.data?.sources ?? []);
  return (
    <div className="week-wrap">
      {/* biome-ignore lint/a11y/noNoninteractiveTabindex: the strip scrolls sideways on narrow screens, so it takes focus for the arrow keys */}
      <ol className="week" aria-label={first > today ? '다음 주 일정' : '이번 주 일정'} tabIndex={0}>
        {days.map((day) => {
          const own = events.filter((e) => e.date === day);
          return (
            <li key={day} className={day === today ? 'week-col is-today' : day < today ? 'week-col is-past' : 'week-col'}>
              <p className="week-day">
                <b>{Number(day.slice(8, 10))}일 {WEEKDAY_NAMES[new Date(`${day}T00:00:00Z`).getUTCDay()]}</b>
                {day === today && <span>오늘</span>}
              </p>
              {own.length > 0 && (
                <ul className="week-events">
                  {own.map((e) => (
                    <li key={e.id} className={`week-ev is-${e.category}`} title={`${e.title}\n${CATEGORY_LABEL[e.category]} · ${e.detail}`}>
                      {e.title}
                      <small>{e.time ?? e.detail}</small>
                    </li>
                  ))}
                </ul>
              )}
            </li>
          );
        })}
      </ol>
      <CacheStatus cached={stockEvents} label="종목 일정" />
      {stockEvents.data === null && stockEvents.error === null && <p className="card-note">아직 종목 일정을 가져오지 않았습니다.</p>}
      {notes.map((note) => <p key={note} className="stocks-sub">{note}</p>)}
    </div>
  );
}

/**
 * Upcoming FOMC, CPI, option expiries, KOSPI 200 and MSCI index reviews, Korean export statistics, the
 * watchlist's earnings, dividend and lock-up dates and the auto-trading ETFs' distribution ex-dates, with
 * category filters.
 * `days` bounds the window from today; `limit` caps the rows (home card).
 */
export function MarketSchedule({ days, limit, label }: { days: number; limit?: number; label: string }) {
  const [filter, setFilter] = useState<Filter>('all');
  const stockEvents = useCached(caches.stocksEvents);
  const today = kstToday(new Date());
  const until = addDays(today, days);
  const all = [...marketEvents(today, until), ...stockScheduleEvents(stockEvents.data?.events ?? [], today, until)]
    .filter((e) => filter === 'all' || e.category === filter)
    .sort((a, b) => a.date.localeCompare(b.date) || (a.time ?? '').localeCompare(b.time ?? '') || a.id.localeCompare(b.id));
  const shown = limit === undefined ? all : all.slice(0, limit);
  const sources = stockEvents.data?.sources ?? [];
  const notes = sourceNotes(sources);
  const attribution = attributionOf(sources);

  return (
    <div className="stocks-schedule">
      <fieldset className="stocks-schedule-filters" aria-label={`${label} 분류`}>
        {FILTERS.map(({ id, label: text }) => (
          <button key={id} type="button" aria-pressed={filter === id} onClick={() => setFilter(id)}>{text}</button>
        ))}
      </fieldset>
      {(filter === 'all' || filter === 'mine') && <CacheStatus cached={stockEvents} label="종목 일정" />}
      {shown.length === 0 ? (
        <p className="card-note">
          {filter === 'mine' && stockEvents.data === null
            ? '아직 종목 일정을 가져오지 않았습니다.'
            : today > SCHEDULE_COVERAGE_END && filter !== 'mine' ? '수록된 일정이 끝났습니다.' : '이 기간에 일정이 없습니다.'}
        </p>
      ) : (
        <ScheduleList events={shown} today={today} label={label} />
      )}
      {limit !== undefined && all.length > shown.length && (
        <p className="stocks-sub">외 {all.length - shown.length}건 · 일정 탭에서 전체 보기</p>
      )}
      {(filter === 'all' || filter === 'mine') && notes.length > 0 && (
        <ul className="stocks-schedule-notes" aria-label="종목 일정 출처 상태">
          {notes.map((note) => <li key={note} className="stocks-sub">{note}</li>)}
        </ul>
      )}
      <p className="stocks-sub">
        시간은 한국 시간 · 미국 옵션 만기·MSCI 발표와 미국 종목 일정은 현지 날짜 · 분배락은 지난 1년 분배 달로 추정 ·
        경제·수급 일정은 {SCHEDULE_COVERAGE_END.slice(0, 4)}년까지 수록
        {attribution !== null && ` · ${attribution}`}
      </p>
    </div>
  );
}
