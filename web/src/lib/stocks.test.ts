import { describe, expect, it } from 'vitest';
import type { Portfolio, StockCandle, StockHolding } from './model.ts';
import { candleGeometry, holdingRows, marketOf, periodCandles, portfolioTotals } from './stocks.ts';

function holding(currency: 'KRW' | 'USD', marketValue: number, cost: number): StockHolding {
  return {
    symbol: currency === 'KRW' ? '005930' : 'AAPL', name: 'x', currency, quantity: 1, averagePrice: cost,
    price: marketValue, marketValue, profitLoss: marketValue - cost, profitRate: null,
  };
}

function portfolio(usdKrw: number | null): Portfolio {
  return {
    brokers: { toss: true, kis: false },
    usdKrw,
    accounts: [{
      id: 'manual:1', broker: 'manual', name: 'a', error: null,
      holdings: [holding('KRW', 1_000_000, 900_000), holding('USD', 100, 80)],
    }],
  };
}

const candles: StockCandle[] = [
  { date: '2026-11-02', open: 10, high: 12, low: 9, close: 11, volume: 1 },
  { date: '2026-11-03', open: 11, high: 20, low: 10, close: 15, volume: 1 },
  { date: '2026-11-04', open: 15, high: 16, low: 5, close: 6, volume: 1 },
];

describe('stocks helpers', () => {
  it.each([['005930', 'KR'], ['0101N0', 'KR'], ['AAPL', 'US'], ['BRK.B', 'US']])('marketOf(%s) is %s', (symbol, market) => {
    expect(marketOf(symbol)).toBe(market);
  });

  it('sums holdings in won using the exchange rate', () => {
    expect(portfolioTotals(portfolio(1400))).toMatchObject({ value: 1_140_000, cost: 1_012_000, excludedUsd: false });
  });

  it('leaves dollar holdings out without an exchange rate', () => {
    expect(portfolioTotals(portfolio(null))).toMatchObject({ value: 1_000_000, excludedUsd: true });
  });

  it('places the highest price at padTop and the lowest at height - padBottom', () => {
    const g = candleGeometry(candles, { width: 640, height: 280, padLeft: 8, padRight: 64, padTop: 12, padBottom: 24 });
    expect(g.yOf(g.max)).toBe(12);
    expect(g.yOf(g.min)).toBe(256);
    expect(g.bars[1]?.wickTop).toBe(12);
    expect(g.bars[2]?.wickBottom).toBe(256);
  });

  it('keeps the last candles of a period', () => {
    expect(periodCandles(candles, 2)).toEqual(candles.slice(1));
  });

  it('merges a symbol held in two accounts and values dollars in won', () => {
    const p = portfolio(1400);
    const first = p.accounts[0];
    if (first === undefined) throw new Error('fixture');
    p.accounts.push({ ...first, id: 'manual:2', holdings: [holding('KRW', 500_000, 400_000)] });
    expect(holdingRows(p)).toMatchObject([
      { symbol: '005930', quantity: 2, cost: 1_300_000, marketValue: 1_500_000, profitLoss: 200_000, valueKrw: 1_500_000 },
      { symbol: 'AAPL', marketValue: 100, valueKrw: 140_000 },
    ]);
  });
});
