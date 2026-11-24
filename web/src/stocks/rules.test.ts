import { describe, expect, it } from 'vitest';
import type { Portfolio, StockEvent, StockHolding, StockRule } from '../lib/model.ts';
import { checkRules, checksOf, type RuleInputs, worstStatus } from './rules.ts';

function holding(symbol: string, cost: number, value: number | null): StockHolding {
  return {
    symbol, name: symbol, currency: symbol === 'AAPL' ? 'USD' : 'KRW', quantity: 1, averagePrice: cost,
    price: value, marketValue: value, profitLoss: value === null ? null : value - cost, profitRate: null,
  };
}

function portfolio(holdings: StockHolding[], usdKrw: number | null = 1400): Portfolio {
  return { usdKrw, accounts: [{ id: 'manual:1', broker: 'manual', name: 'a', holdings }] };
}

function earnings(symbol: string, date: string): StockEvent {
  return { symbol, name: symbol, kind: 'earnings', date, estimated: false, timing: null, amount: null, exDate: null, shares: null, source: 'dart' };
}

let nextId = 1;
function rule(kind: StockRule['kind'], value: number, symbol: string | null = null, cash: number | null = null): StockRule {
  return { id: nextId++, kind, symbol, value, cash };
}

const base: Omit<RuleInputs, 'portfolio'> = { events: [], watchlist: [], today: '2026-11-23' };

function statuses(rules: StockRule[], p: Portfolio | null, extra: Partial<typeof base> = {}) {
  return checkRules(rules, { ...base, ...extra, portfolio: p }).map((c) => [c.symbol, c.status]);
}

describe('rule checks', () => {
  it('puts a stop-loss near at 80% of the line and active past it', () => {
    const p = portfolio([holding('000001', 100, 95), holding('000002', 100, 91), holding('000003', 100, 90)]);
    expect(statuses([rule('stopLoss', 10)], p)).toEqual([['000001', 'ok'], ['000002', 'near'], ['000003', 'active']]);
  });

  it("lets a symbol's own rule replace the every-holding rule for that symbol", () => {
    const p = portfolio([holding('000001', 100, 95), holding('000002', 100, 95)]);
    const own = rule('stopLoss', 5, '000002');
    expect(statuses([rule('stopLoss', 10), own], p)).toEqual([['000001', 'ok'], ['000002', 'active']]);
  });

  it('weighs a holding among the holdings and cash among holdings plus the rule cash', () => {
    // 600 + 200 held: weights 75% and 25%. With 200 cash the cash weight is 20%.
    const p = portfolio([holding('000001', 500, 600), holding('000002', 200, 200)]);
    const checks = checkRules([rule('weightCap', 50), rule('cashFloor', 21, null, 200)], { ...base, portfolio: p });
    expect(checks.map((c) => [c.symbol, c.status])).toEqual([['000001', 'active'], ['000002', 'ok'], [null, 'active']]);
    expect(checks[0]?.detail).toBe('비중 75%');
    expect(checks[2]?.detail).toBe('현금 20% (200원)');
  });

  it('marks cash near below the floor divided by the near ratio', () => {
    const p = portfolio([holding('000001', 100, 88)]);
    // 12 / 100 = 12% against a 10% floor: under 12.5% is near.
    expect(statuses([rule('cashFloor', 10, null, 12)], p)).toEqual([[null, 'near']]);
  });

  it('cannot weigh while a holding has no price or a dollar holding has no rate', () => {
    expect(statuses([rule('weightCap', 30)], portfolio([holding('000001', 100, 100), holding('000002', 100, null)])))
      .toEqual([['000001', 'unknown'], ['000002', 'unknown']]);
    expect(statuses([rule('cashFloor', 10, null, 0)], portfolio([holding('AAPL', 1, 2)], null))).toEqual([[null, 'unknown']]);
  });

  it('blocks buys from N days before earnings over holdings and the watchlist, near a week before', () => {
    const events = [earnings('000001', '2026-11-28'), earnings('000002', '2026-12-04'), earnings('000003', '2026-12-20')];
    const p = portfolio([holding('000001', 100, 100)]);
    expect(statuses([rule('earningsBlackout', 5)], p, { events, watchlist: ['000002', '000003', '000004'] }))
      .toEqual([['000001', 'active'], ['000002', 'near'], ['000003', 'ok'], ['000004', 'ok']]);
  });

  it('is unknown before the data arrives', () => {
    expect(statuses([rule('stopLoss', 10, '000001'), rule('earningsBlackout', 3, '000001')], null, { events: null }))
      .toEqual([['000001', 'unknown'], ['000001', 'unknown']]);
  });

  it('orders the checks of a symbol by importance', () => {
    const p = portfolio([holding('000001', 100, 85), holding('000002', 100, 115)]);
    // A 42.5% weight is fine under a 100% cap while the stop-loss is crossed.
    const checks = checkRules([rule('weightCap', 100), rule('stopLoss', 10)], { ...base, portfolio: p });
    expect(checksOf(checks, '000001').map((c) => c.rule.kind)).toEqual(['stopLoss', 'weightCap']);
    expect(worstStatus(checks.map((c) => c.status))).toBe('active');
    expect(worstStatus([])).toBe('ok');
  });
});
