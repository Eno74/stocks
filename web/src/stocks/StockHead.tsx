// The stock tab's header: who the symbol is, its price and change, and one row of figures (market cap,
// the 52-week range, PER, PBR, the grade, the next results date), each value over its name.
import type { ReactNode } from 'react';
import { formatKrw, formatUsd } from '../lib/format.ts';
import { formatTime } from '../ui/CacheStatus.tsx';
import { CardState } from '../ui/Card.tsx';
import { Num } from '../ui/Figure.tsx';
import type { FundamentalCell } from './fundamentals.ts';
import { GradeChip } from './Grades.tsx';
import { gradeTitle } from './grades.ts';
import type { StockCandle, StockCurrency, StockEvent, StockGrade, StockQuote } from './model.ts';
import { DayQuoteStrip } from './StockAside.tsx';
import { FlashPrice, LiveLabel } from './StockChange.tsx';
import { SignedChange } from './SignedChange.tsx';
import { EVENT_WARNING_DAYS, stockEventTitle } from './stockEvents.ts';
import { fiftyTwoWeekRange } from './stockIndicators.ts';

const TIMING_SHORT = { pre: '장 전', post: '장 마감 후' } as const;
const MONTH_DAY = new Intl.DateTimeFormat('ko-KR', { month: 'long', day: 'numeric', timeZone: 'UTC' });

/** A price without the currency word: 24,500 or $189.50, for figures whose unit is plain. */
export function plainPrice(value: number, currency: StockCurrency): string {
  return currency === 'KRW' ? formatKrw(value, false) : formatUsd(value);
}

/** A stored figure as value and small unit (1.21조, 11.2배); a dash keeps its reason under the name. */
function FigureValue({ cell }: { cell: FundamentalCell }) {
  const match = /^(.*\d)(\D+)$/.exec(cell.text);
  return match === null ? <Num text={cell.text} /> : <Num text={match[1] ?? ''} unit={match[2]} />;
}

function Fact({ name, note, title, className, children }: {
  name: string;
  note?: string | null;
  title?: string;
  className?: string;
  children: ReactNode;
}) {
  return (
    <div className={className} title={title}>
      <dt>{name}{note != null && <small className="stocks-stat-why">{note}</small>}</dt>
      <dd>{children}</dd>
    </div>
  );
}

export interface HeadEarnings {
  event: StockEvent;
  days: number;
}

export function StockHead({ symbol, market, name, quote, quoteError, quoteLoading, liveLabel, currency, daily, cell, statsNote, basis, grade, earnings, actions }: {
  symbol: string;
  market: string;
  name: string;
  quote: StockQuote | null;
  quoteError: string | null;
  quoteLoading: boolean;
  liveLabel: string | null;
  currency: StockCurrency;
  daily: readonly StockCandle[] | null;
  cell: (field: 'marketCap' | 'per' | 'pbr') => FundamentalCell;
  statsNote: string | undefined;
  /** What PER and PBR are measured on (fundamentalsBasis); null without a snapshot. */
  basis: { per: string; pbr: string } | null;
  grade: StockGrade | undefined;
  earnings: HeadEarnings | null;
  /** The buttons under the name: the watchlist star (when the watchlist is known) and 알림 추가. */
  actions: ReactNode;
}) {
  const year = daily === null ? null : fiftyTwoWeekRange(daily);
  const now = quote?.price ?? null;
  const low = year === null ? null : Math.min(year.low, now ?? year.low);
  const high = year === null ? null : Math.max(year.high, now ?? year.high);
  const place = low === null || high === null || now === null || high === low ? null : (now - low) / (high - low);
  const fields = { marketCap: cell('marketCap'), per: cell('per'), pbr: cell('pbr') };
  return (
    <div className="stocks-head-main">
      <div className="stocks-head-name">
        <p className="stocks-head-id">
          <span>{symbol}</span>
          <span className="stocks-head-tag">{quote?.market ?? market}</span>
        </p>
        <h2 id="stocks-quote-h">{name}</h2>
        <div className="stocks-head-actions">{actions}</div>
      </div>
      <div className="stocks-head-quote">
        {quote !== null ? (
          <>
            <p className="stocks-head-price">
              <strong className="stocks-quote-price">
                <FlashPrice value={quote.price}>
                  {currency === 'KRW' ? <Num text={plainPrice(quote.price, currency)} unit="원" /> : <Num text={plainPrice(quote.price, currency)} />}
                </FlashPrice>
              </strong>
              <SignedChange change={quote.change} rate={quote.changeRate} format={(value) => plainPrice(value, currency)} />
            </p>
            <p className="stocks-head-asof">
              {liveLabel !== null
                ? <LiveLabel label={liveLabel} />
                : quote.at !== null && <span className="stock-live">{formatTime(Date.parse(quote.at))} 기준</span>}
            </p>
          </>
        ) : quoteError !== null ? (
          <CardState kind="error">{quoteError}</CardState>
        ) : quoteLoading ? (
          <CardState kind="loading">시세를 불러오는 중입니다…</CardState>
        ) : (
          <CardState kind="empty">시세 없음</CardState>
        )}
      </div>
      <dl className="stocks-head-stats" title={statsNote}>
        <Fact name="시가총액" note={fields.marketCap.reason}><FigureValue cell={fields.marketCap} /></Fact>
        <Fact
          name="52주 범위"
          note={year === null && daily !== null ? '1년 미만' : null}
          className="stocks-head-year"
          title={year === null ? undefined : `최저 ${year.lowDate} · 최고 ${year.highDate}`}
        >
          {low === null || high === null ? (
            <Num text="—" />
          ) : (
            <>
              <span className="stocks-head-year-ends">
                <Num text={plainPrice(low, currency)} />
                <Num text={plainPrice(high, currency)} />
              </span>
              <span className="stocks-head-year-bar" aria-hidden="true">
                {place !== null && <i style={{ left: `${(place * 100).toFixed(1)}%` }} />}
              </span>
            </>
          )}
        </Fact>
        <Fact name="PER" note={fields.per.reason ?? basis?.per}><FigureValue cell={fields.per} /></Fact>
        <Fact name="PBR" note={fields.pbr.reason ?? basis?.pbr}><FigureValue cell={fields.pbr} /></Fact>
        <Fact name={gradeTitle(grade)}>
          {grade === undefined ? <span className="stocks-head-none">등급 없음</span> : <GradeChip grade={grade.grade} strong={grade.strong} />}
        </Fact>
        <Fact
          name={earnings === null
            ? '다음 실적'
            : `다음 실적 D-${earnings.days}${earnings.event.timing === null ? '' : ` ${TIMING_SHORT[earnings.event.timing]}`}`}
          className={earnings !== null && earnings.days <= EVENT_WARNING_DAYS ? 'is-soon' : undefined}
          title={earnings === null ? undefined : `${stockEventTitle(earnings.event)} · ${earnings.event.date}`}
        >
          {earnings === null
            ? <Num text="—" />
            : `${MONTH_DAY.format(new Date(`${earnings.event.date}T00:00:00Z`))}${earnings.event.estimated ? ' (예상)' : ''}`}
        </Fact>
      </dl>
      {quote !== null && <DayQuoteStrip symbol={symbol} quote={quote} daily={daily} currency={currency} />}
    </div>
  );
}
