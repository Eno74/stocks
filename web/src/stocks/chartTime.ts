// The price chart's time axis: bar labels, the date tag under the crosshair and the boundary ticks
// (months, years, days, hours) the price, volume and RSI panes share.
import type { StockCandle, StockInterval } from './model.ts';
import { isMinuteInterval } from './stocks.ts';

const WEEKDAYS = ['일', '월', '화', '수', '목', '금', '토'] as const;

const pad2 = (n: number) => String(n).padStart(2, '0');

/** Numeric year, month and day of a "YYYY-MM-DD" trading date. */
function parts(date: string): { y: number; m: number; d: number } {
  const [y = '0', m = '0', d = '0'] = date.split('-');
  return { y: Number(y), m: Number(m), d: Number(d) };
}

/** A minute bar's start, read in local time; daily bars have none. */
function startOf(candle: StockCandle): Date | null {
  return candle.at === undefined ? null : new Date(candle.at);
}

/** A daily bar's date ("11.25", monthly "26.11"), or a minute bar's local start time ("09:31", "11.25 09:31" with `withDate`). */
export function barLabel(candle: StockCandle, interval: StockInterval, withDate: boolean): string {
  const at = startOf(candle);
  if (at === null) {
    const { y, m, d } = parts(candle.date);
    return interval === 'month' ? `${String(y).slice(2)}.${pad2(m)}` : `${m}.${pad2(d)}`;
  }
  const time = `${pad2(at.getHours())}:${pad2(at.getMinutes())}`;
  return withDate ? `${at.getMonth() + 1}.${pad2(at.getDate())} ${time}` : time;
}

/**
 * The tag under the crosshair: "12.18 금" for a day, "26.12.14" for the week starting then, "2026.12" for a
 * month, the start time for a minute bar ("12.18 14:20" over several days).
 */
export function crossLabel(candle: StockCandle, interval: StockInterval, severalDays: boolean): string {
  if (isMinuteInterval(interval)) return barLabel(candle, interval, severalDays);
  const { y, m, d } = parts(candle.date);
  if (interval === 'month') return `${y}.${pad2(m)}`;
  if (interval === 'week') return `${String(y).slice(2)}.${m}.${pad2(d)}`;
  return `${m}.${pad2(d)} ${WEEKDAYS[new Date(Date.UTC(y, m - 1, d)).getUTCDay()]}`;
}

/** A boundary on the time axis: the first bar of a new year, month, day or hour. */
export interface TimeTick {
  index: number;
  label: string;
  /** Years over months, days over hours: kept first when labels crowd. */
  major: boolean;
}

/**
 * Boundaries between oldest-first bars: years and months for day and week bars, years and quarters for
 * month bars, trading dates and local hours for minute bars. The first bar starts nothing.
 */
export function timeTicks(candles: readonly StockCandle[], interval: StockInterval): TimeTick[] {
  const out: TimeTick[] = [];
  for (let i = 1; i < candles.length; i++) {
    const before = candles[i - 1];
    const bar = candles[i];
    if (before === undefined || bar === undefined) continue;
    if (isMinuteInterval(interval)) {
      const at = startOf(bar);
      const prev = startOf(before);
      if (bar.date !== before.date) {
        const { m, d } = parts(bar.date);
        out.push({ index: i, label: `${m}.${pad2(d)}`, major: true });
      } else if (at !== null && prev !== null && at.getHours() !== prev.getHours()) {
        out.push({ index: i, label: `${at.getHours()}시`, major: false });
      }
      continue;
    }
    const now = parts(bar.date);
    const then = parts(before.date);
    if (now.y !== then.y) {
      out.push({ index: i, label: `${now.y}년`, major: true });
    } else if (now.m !== then.m && (interval !== 'month' || now.m % 3 === 1)) {
      out.push({ index: i, label: `${now.m}월`, major: false });
    }
  }
  return out;
}

/**
 * Ticks whose labels stay `gap` pixels apart at `xOf(index)`: major ticks first, then the minor ones
 * that still fit; returned in time order.
 */
export function thinTicks(ticks: readonly TimeTick[], xOf: (index: number) => number, gap: number): TimeTick[] {
  const kept: TimeTick[] = [];
  const fits = (tick: TimeTick) => kept.every((k) => Math.abs(xOf(k.index) - xOf(tick.index)) >= gap);
  for (const tick of ticks) if (tick.major && fits(tick)) kept.push(tick);
  for (const tick of ticks) if (!tick.major && fits(tick)) kept.push(tick);
  return kept.sort((a, b) => a.index - b.index);
}
