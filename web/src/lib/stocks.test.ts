import { describe, expect, it } from 'vitest';
import type { Portfolio, StockCandle, StockHolding } from './model.ts';
import { candleGeometry, holdingRows, marketOf, periodCandles, portfolioTotals, sparklinePoints, spreadLabels } from './stocks.ts';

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

describe('chart labels', () => {
  it('leaves labels that are far enough apart where they are', () => {
    expect(spreadLabels([20, 100, 180], 22, 10, 230)).toEqual([20, 100, 180]);
  });

  it('pushes crowded labels apart in order', () => {
    expect(spreadLabels([100, 105, 110], 22, 10, 230)).toEqual([100, 122, 144]);
  });

  it('keeps crowded labels inside the pane near its bottom and top', () => {
    expect(spreadLabels([220, 225, 240], 22, 10, 230)).toEqual([186, 208, 230]);
    expect(spreadLabels([0, 2, 4], 22, 10, 230)).toEqual([10, 32, 54]);
  });

  it('draws a sparkline from the lowest close at the bottom to the highest at the top', () => {
    expect(sparklinePoints([10, 30, 20], 100, 32)).toBe('0.0,32.0 50.0,0.0 100.0,16.0');
    expect(sparklinePoints([5, 5], 100, 32)).toBe('0.0,16.0 100.0,16.0');
    expect(sparklinePoints([5], 100, 32)).toBe('');
  });
});
