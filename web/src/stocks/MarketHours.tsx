import { useEffect, useState } from 'react';
import { caches } from '../lib/cache.ts';
import { useCached } from '../lib/useCached.ts';
import { type Venue, venueStatus, venueStatusText, venueStatusWhen } from './marketSchedule.ts';

const VENUES: readonly { venue: Venue; label: string }[] = [
  { venue: 'KRX', label: 'KRX' },
  { venue: 'NXT', label: 'NXT' },
  { venue: 'NASDAQ', label: '나스닥' },
  { venue: 'NYSE', label: 'NYSE' },
];

/** The browser's clock, read again at the start of every minute so the countdowns turn with it. */
function useMinute(): Date {
  const [now, setNow] = useState(() => new Date());
  useEffect(() => {
    let timer = 0;
    const tick = () => {
      const at = new Date();
      setNow(at);
      timer = window.setTimeout(tick, 60_000 - (at.getTime() % 60_000));
    };
    timer = window.setTimeout(tick, 60_000 - (Date.now() % 60_000));
    return () => window.clearTimeout(timer);
  }, []);
  return now;
}

/**
 * The row under the market strip: where KRX, NXT, Nasdaq and NYSE are now (a dot filled in the regular
 * session, a ring in a pre- or after-market session, grey when closed) and how long until the next change,
 * on the server's market calendar (marketSchedule.ts). The title gives that change in Seoul time.
 */
export function MarketHours() {
  // Subscribed so the row follows the server's calendar when it arrives or changes.
  useCached(caches.stocksCalendar);
  const now = useMinute();
  return (
    <section className="market-hours" aria-label="장 상태">
      <ul>
        {VENUES.map(({ venue, label }) => {
          const status = venueStatus(venue, now);
          return (
            <li key={venue} title={venueStatusWhen(status, now)} className={status.phase === null ? 'is-closed' : `is-${status.phase}`}>
              <span className="market-hours-dot" aria-hidden="true" />
              <span className="strip-name">{label}</span>
              <span className="market-hours-state">{venueStatusText(status, now)}</span>
            </li>
          );
        })}
      </ul>
    </section>
  );
}
