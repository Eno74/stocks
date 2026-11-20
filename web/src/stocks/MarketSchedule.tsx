import { useState } from 'react';
import {
  addDays,
  ddayLabel,
  kstToday,
  type MarketEventCategory,
  marketEvents,
  SCHEDULE_COVERAGE_END,
} from '../lib/marketSchedule.ts';

type Filter = 'all' | MarketEventCategory;

const FILTERS: readonly { id: Filter; label: string }[] = [
  { id: 'all', label: '전체' },
  { id: 'economy', label: '경제' },
  { id: 'flow', label: '수급' },
];

const CATEGORY_LABEL: Record<MarketEventCategory, string> = { economy: '경제', flow: '수급' };
const DATE = new Intl.DateTimeFormat('ko-KR', { month: 'numeric', day: 'numeric', weekday: 'short', timeZone: 'UTC' });

/**
 * Upcoming FOMC, CPI, option expiries and Korean export statistics with category filters.
 * `days` bounds the window from today; `limit` caps the rows (home card).
 */
export function MarketSchedule({ days, limit, label }: { days: number; limit?: number; label: string }) {
  const [filter, setFilter] = useState<Filter>('all');
  const today = kstToday(new Date());
  const all = marketEvents(today, addDays(today, days)).filter((e) => filter === 'all' || e.category === filter);
  const shown = limit === undefined ? all : all.slice(0, limit);

  return (
    <div className="stocks-schedule">
      <fieldset className="stocks-schedule-filters" aria-label={`${label} 분류`}>
        {FILTERS.map(({ id, label: text }) => (
          <button key={id} type="button" aria-pressed={filter === id} onClick={() => setFilter(id)}>{text}</button>
        ))}
      </fieldset>
      {shown.length === 0 ? (
        <p className="stocks-note">
          {today > SCHEDULE_COVERAGE_END ? '수록된 일정이 끝났습니다.' : '이 기간에 일정이 없습니다.'}
        </p>
      ) : (
        <ul className="stocks-schedule-list" aria-label={label}>
          {shown.map((e) => (
            <li key={e.id} className={`stocks-schedule-item is-${e.category}`}>
              <span className="stocks-schedule-dday">{ddayLabel(today, e.date)}</span>
              <span className="stocks-schedule-when">
                {DATE.format(new Date(`${e.date}T00:00:00Z`))}
                {e.time !== null && ` ${e.time}`}
              </span>
              <span className="stocks-schedule-what">
                <span className="stocks-name">{e.title}</span>
                <span className="stocks-sub">{CATEGORY_LABEL[e.category]} · {e.detail}</span>
              </span>
            </li>
          ))}
        </ul>
      )}
      {limit !== undefined && all.length > shown.length && (
        <p className="stocks-sub">외 {all.length - shown.length}건 · 일정 탭에서 전체 보기</p>
      )}
      <p className="stocks-sub">시간은 한국 시간 · 미국 옵션 만기는 현지 날짜 · {SCHEDULE_COVERAGE_END.slice(0, 4)}년까지 수록</p>
    </div>
  );
}
