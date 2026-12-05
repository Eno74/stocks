import { describe, expect, it } from 'vitest';
import { toLiveStatus, toLiveTicks } from './api.ts';
import { type LiveTrade, liveLabel, tradingDateOf, withLiveCandle, withLiveTick, withTrade } from './live.ts';
import type { LiveTick, StockCandle, StockQuote } from './model.ts';
import { periodIntervals } from './stocks.ts';

const quote: StockQuote = {
  symbol: '005930',
  name: '삼성전자',
  market: 'KOSPI',
  currency: 'KRW',
  price: 71000,
  previousClose: 70000,
  change: 1000,
  changeRate: 1000 / 70000 * 100,
  at: '2026-11-25T10:00:00+09:00',
};

describe('withLiveTick', () => {
  it('takes a newer trade and recomputes the change against the previous close', () => {
    const live = withLiveTick(quote, { symbol: '005930', price: 72100, at: '2026-11-25T10:00:05+09:00' });
    expect(live).toMatchObject({ price: 72100, change: 2100, at: '2026-11-25T10:00:05+09:00' });
    expect(live.changeRate).toBeCloseTo(3);
  });

  it('keeps the quote when the tick is not newer', () => {
    expect(withLiveTick(quote, { symbol: '005930', price: 1, at: '2026-11-25T09:59:59+09:00' })).toBe(quote);
  });

  it('leaves the change unknown for a trade of a later trading date', () => {
    const live = withLiveTick(quote, { symbol: '005930', price: 71500, at: '2026-11-26T08:00:01+09:00' });
    expect(live).toMatchObject({ price: 71500, change: null, changeRate: null });
  });
});

describe('tradingDateOf', () => {
  it('runs a US trading date from 20:00 New York time the day before', () => {
    // 2026-11-25 10:30 KST is 20:30 on the 24th in New York: the 25th's day-time session.
    expect(tradingDateOf('AAPL', Date.parse('2026-11-25T10:30:00+09:00'))).toBe('2026-11-25');
    expect(tradingDateOf('AAPL', Date.parse('2026-11-25T06:00:00+09:00'))).toBe('2026-11-24');
    expect(tradingDateOf('005930', Date.parse('2026-11-25T00:30:00+09:00'))).toBe('2026-11-25');
  });
});

describe('withLiveCandle', () => {
  const candles: StockCandle[] = [
    { date: '2026-11-25', at: '2026-11-25T09:00:00+09:00', open: 100, high: 105, low: 99, close: 104, volume: 10 },
    { date: '2026-11-25', at: '2026-11-25T09:05:00+09:00', open: 104, high: 106, low: 103, close: 105, volume: 20 },
  ];

  it('folds a trade into the last bar it falls in', () => {
    const got = withLiveCandle(candles, { symbol: '005930', price: 108, at: '2026-11-25T09:07:30+09:00' }, 5, '005930');
    expect(got).toHaveLength(2);
    expect(got[1]).toMatchObject({ open: 104, high: 108, low: 103, close: 108, volume: 20 });
  });

  it('opens the next bar of the same trading date', () => {
    const got = withLiveCandle(candles, { symbol: '005930', price: 102, at: '2026-11-25T09:11:00+09:00' }, 5, '005930');
    expect(got).toHaveLength(3);
    expect(got[2]).toMatchObject({ date: '2026-11-25', open: 102, close: 102, volume: 0 });
    expect(Date.parse(got[2]?.at ?? '')).toBe(Date.parse('2026-11-25T09:10:00+09:00'));
  });

  it('ignores older trades, other symbols and a new trading date', () => {
    expect(withLiveCandle(candles, { symbol: '005930', price: 1, at: '2026-11-25T09:04:00+09:00' }, 5, '005930')).toBe(candles);
    expect(withLiveCandle(candles, { symbol: 'AAPL', price: 1, at: '2026-11-25T09:07:00+09:00' }, 5, '005930')).toBe(candles);
    expect(withLiveCandle(candles, { symbol: '005930', price: 1, at: '2026-11-26T08:00:00+09:00' }, 5, '005930')).toBe(candles);
  });
});

describe('liveLabel', () => {
  const now = Date.parse('2026-11-25T10:01:00+09:00');
  const tick = { symbol: '005930', price: 1, at: '2026-11-25T10:00:30+09:00' };

  it('says 실시간 only while streamed trades keep coming', () => {
    expect(liveLabel('live', tick, undefined, now)).toBe('실시간');
    expect(liveLabel('live', tick, undefined, now + 10 * 60_000)).toBeNull();
    expect(liveLabel('live', undefined, undefined, now)).toBeNull();
  });

  it('labels a late or polled feed', () => {
    expect(liveLabel('delayed', tick, 900, now)).toBe('15분 지연');
    expect(liveLabel('delayed', tick, 40, now)).toBe('지연');
    expect(liveLabel('poll', undefined, undefined, now)).toBe('10초 간격');
    expect(liveLabel(undefined, tick, undefined, now)).toBeNull();
  });
});

describe('live events', () => {
  it('reads status and ticks and rejects other shapes', () => {
    expect(toLiveStatus('{"symbols":{"AAPL":"delayed","005930":"live"},"delaySeconds":{"US":900}}')).toEqual({
      symbols: { AAPL: 'delayed', '005930': 'live' },
      delaySeconds: { US: 900 },
    });
    expect(toLiveStatus('{"symbols":{"AAPL":"fast"},"delaySeconds":{}}')).toBeNull();
    expect(toLiveStatus('nope')).toBeNull();
    expect(toLiveTicks('[{"symbol":"AAPL","price":243.26,"at":"2026-06-18T23:30:00+09:00"}]')).toEqual([
      { symbol: 'AAPL', price: 243.26, at: '2026-06-18T23:30:00+09:00' },
    ]);
    expect(toLiveTicks('[{"symbol":"AAPL","price":"243.26","at":"x"}]')).toBeNull();
    expect(toLiveTicks('[{"symbol":"005930","price":71000,"volume":12,"at":"2026-06-18T10:00:00+09:00"}]')).toEqual([
      { symbol: '005930', price: 71000, volume: 12, at: '2026-06-18T10:00:00+09:00' },
    ]);
    expect(toLiveTicks('[{"symbol":"005930","price":71000,"volume":"12","at":"2026-06-18T10:00:00+09:00"}]')).toBeNull();
  });
});

describe('withTrade', () => {
  const at = (second: number) => `2026-11-25T10:00:0${second}+09:00`;
  const tick = (second: number, price: number, volume?: number): LiveTick =>
    volume === undefined ? { symbol: '005930', price, at: at(second) } : { symbol: '005930', price, volume, at: at(second) };

  it('puts each new trade first and keeps at most the limit', () => {
    let list: readonly LiveTrade[] = [];
    for (let second = 1; second <= 4; second++) list = withTrade(list, tick(second, 71000 + second * 100, second), 3);
    expect(list.map((t) => [t.price, t.seq])).toEqual([[71400, 4], [71300, 3], [71200, 2]]);
  });

  it('skips an older trade and the same trade sent again, but keeps another trade of the same second', () => {
    const list = [{ ...tick(5, 71000, 3), seq: 1 }];
    expect(withTrade(list, tick(4, 70900, 1), 30)).toBe(list);
    expect(withTrade(list, tick(5, 71000, 3), 30)).toBe(list);
    expect(withTrade(list, tick(5, 71100, 3), 30).map((t) => t.price)).toEqual([71100, 71000]);
  });
});

describe('chart periods', () => {
  it('allows minute intervals in minute periods and daily ones in the rest', () => {
    expect(periodIntervals('1D')).toEqual(['1m', '5m', '15m']);
    expect(periodIntervals('5D')).toEqual(['5m', '15m']);
    expect(periodIntervals('3M')).toEqual(['day', 'week']);
    expect(periodIntervals('3Y')).toEqual(['week', 'month']);
  });
});
