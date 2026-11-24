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
} from '../lib/marketSchedule.ts';
import { attributionOf, sourceNotes, stockScheduleEvents } from '../lib/stockEvents.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus } from '../widgets/CacheStatus.tsx';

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

/**
 * Upcoming FOMC, CPI, option expiries, Korean export statistics and the watchlist's and holdings'
 * earnings, dividend and lock-up dates, with category filters.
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
        시간은 한국 시간 · 미국 옵션 만기와 미국 종목 일정은 현지 날짜 · 경제·수급 일정은 {SCHEDULE_COVERAGE_END.slice(0, 4)}년까지 수록
        {attribution !== null && ` · ${attribution}`}
      </p>
    </div>
  );
}
