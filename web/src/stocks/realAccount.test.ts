import { describe, expect, it } from 'vitest';
import type { TradingAccount, TradingAccountPosition } from '../lib/model.ts';
import { accountGroups, accountTotal, sharesText } from './realAccount.ts';

// Made-up companies and amounts.
function position(symbol: string, name: string, value: number, pnl: number): TradingAccountPosition {
  const dollar = /^[A-Z]/.test(symbol);
  return { symbol, name, market: dollar ? 'US' : 'KR', currency: dollar ? 'USD' : 'KRW', quantity: 1, avgPrice: value - pnl, price: value,
    cost: value - pnl, value, pnl, pnlRate: pnl / (value - pnl), dayPnl: 0, dayRate: 0 };
}

const account: TradingAccount = {
  at: '2026-12-21T05:00:00Z',
  usdkrw: 1_400,
  positions: [
    position('ZZZA', 'Demo Alpha', 100, 20),
    position('000001', '가상전자', 50_000, -5_000),
    position('ZZZB', 'Demo Beta', 300, -10),
    position('000002', '나중바이오', 80_000, 8_000),
    position('000003', '가나화학', 80_000, 0),
  ],
  cost: { krw: 207_000, usd: 390 },
  value: { krw: 210_000, usd: 400 },
  pnl: { krw: 3_000, usd: 10 },
  dayPnl: { krw: 1_000, usd: -2 },
  pnlRate: 0.0225,
  dayRate: 0.0004,
};

describe('the real account', () => {
  it('lists 국내 then 해외, each by market value, then by name', () => {
    const groups = accountGroups(account);
    expect(groups.map((g) => g.label)).toEqual(['국내 주식', '해외 주식']);
    expect(groups[0]?.rows.map((r) => r.position.symbol)).toEqual(['000003', '000002', '000001']);
    expect(groups[1]?.rows.map((r) => r.position.symbol)).toEqual(['ZZZB', 'ZZZA']);
  });

  it('shows dollar amounts in won at the rate and sums each group in its currency', () => {
    const [kr, us] = accountGroups(account);
    expect(kr).toMatchObject({ currency: 'KRW', value: 210_000, valueKrw: 210_000, pnlKrw: 3_000 });
    expect(kr?.rate).toBeCloseTo(3_000 / 207_000);
    expect(us).toMatchObject({ currency: 'USD', value: 400, valueKrw: 560_000, pnl: 10, pnlKrw: 14_000 });
    expect(us?.rows[0]).toMatchObject({ valueKrw: 420_000, pnlKrw: -14_000 });
    const total = accountTotal(account);
    expect(total).toMatchObject({ value: 770_000, cost: 753_000, pnl: 17_000, dayPnl: -1_800 });
    // The rates belong to the amounts beside them, not to Toss's own (0.0225 and 0.0004), which counts the exchange rate.
    expect(total.rate).toBeCloseTo(17_000 / 753_000);
    expect(total.dayRate).toBeCloseTo(-1_800 / 771_800);
  });

  it('has no won total of dollar stocks without the rate, and needs none without them', () => {
    const noRate = { ...account, usdkrw: null };
    expect(accountTotal(noRate)).toEqual({ value: null, cost: null, pnl: null, dayPnl: null, rate: null, dayRate: null });
    expect(accountGroups(noRate)[1]).toMatchObject({ valueKrw: null, pnlKrw: null });
    const won = { ...noRate, positions: account.positions.filter((p) => p.currency === 'KRW'), cost: { krw: 207_000, usd: 0 },
      value: { krw: 210_000, usd: 0 }, pnl: { krw: 3_000, usd: 0 }, dayPnl: { krw: 1_000, usd: 0 } };
    expect(accountTotal(won)).toMatchObject({ value: 210_000, cost: 207_000, pnl: 3_000, dayPnl: 1_000 });
    expect(accountGroups(won).map((g) => g.market)).toEqual(['KR']);
  });

  it('links a holding to its analysis screen only when that screen takes its symbol and market', () => {
    const held = { ...account, positions: [position('000001', '가상전자', 1, 0), position('ZZZA', 'Demo Alpha', 1, 0),
      { ...position('ZZZB', 'Demo Beta', 1, 0), symbol: 'zzzb' }, { ...position('000002', '나중바이오', 1, 0), market: 'US' as const }] };
    const hrefs = Object.fromEntries(accountGroups(held).flatMap((g) => g.rows).map((r) => [r.position.symbol, r.href]));
    expect(hrefs).toEqual({ '000001': '#/stock/000001', ZZZA: '#/stock/ZZZA', zzzb: null, '000002': null });
  });

  it('counts shares as Toss does, fractions included', () => {
    expect(sharesText(1200)).toBe('1,200주');
    expect(sharesText(2.5)).toBe('2.5주');
    expect(sharesText(0.123456)).toBe('0.123456주');
  });
});
