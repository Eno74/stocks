// The owner's real Toss account as the account screen shows it (GET /api/trading/account): grouped and
// ordered as Toss's own holdings list is, 국내 주식 then 해외 주식, each by market value, its dollar
// amounts also in won at Toss's USD/KRW middle rate.
import type { TradingAccount, TradingAccountPosition } from '../lib/model.ts';
import { stocksHash } from '../lib/route.ts';
import { isStockSymbol, marketOf } from './stocks.ts';

/**
 * One holding with its market value and profit in won (the same for a won stock, null for a dollar one
 * without a rate), and the hash of its stock analysis screen: null when that screen cannot show it (a
 * symbol it does not take, or one it would read as the other market's).
 */
export interface AccountRow {
  position: TradingAccountPosition;
  valueKrw: number | null;
  pnlKrw: number | null;
  href: string | null;
}

/** 국내 주식 or 해외 주식: the holdings by market value, and their sums in the group's currency and in won. */
export interface AccountGroup {
  market: 'KR' | 'US';
  label: string;
  currency: 'KRW' | 'USD';
  rows: AccountRow[];
  cost: number;
  value: number;
  pnl: number;
  /** pnl over cost; null with no cost. */
  rate: number | null;
  valueKrw: number | null;
  pnlKrw: number | null;
}

const GROUPS = [
  { market: 'KR', label: '국내 주식', currency: 'KRW', key: 'krw' },
  { market: 'US', label: '해외 주식', currency: 'USD', key: 'usd' },
] as const;

/** The account's groups that hold anything, 국내 first, each by market value (the larger first, then by name). */
export function accountGroups(account: TradingAccount): AccountGroup[] {
  const rate = account.usdkrw;
  const inWon = (amount: number, currency: 'KRW' | 'USD') => (currency === 'KRW' ? amount : rate === null ? null : amount * rate);
  return GROUPS.flatMap(({ market, label, currency, key }) => {
    const held = account.positions.filter((p) => p.market === market);
    if (held.length === 0) return [];
    const rows = held
      .sort((a, b) => b.value - a.value || a.name.localeCompare(b.name, 'ko'))
      .map((position) => ({
        position, valueKrw: inWon(position.value, currency), pnlKrw: inWon(position.pnl, currency),
        href: isStockSymbol(position.symbol) && marketOf(position.symbol) === market ? stocksHash('stock', position.symbol) : null,
      }));
    const cost = account.cost[key];
    const pnl = account.pnl[key];
    return [{
      market, label, currency, rows, cost, value: account.value[key], pnl, rate: cost > 0 ? pnl / cost : null,
      valueKrw: inWon(account.value[key], currency), pnlKrw: inWon(pnl, currency),
    }];
  });
}

/** The whole account in won: its market value, cost, profit and today's profit; null without the rate its dollar stocks need. */
export interface AccountTotal {
  value: number | null;
  cost: number | null;
  pnl: number | null;
  dayPnl: number | null;
}

export function accountTotal(account: TradingAccount): AccountTotal {
  if (account.usdkrw === null && account.positions.some((p) => p.currency === 'USD')) {
    return { value: null, cost: null, pnl: null, dayPnl: null };
  }
  // Without dollar stocks the dollar sums are 0.
  const r = account.usdkrw ?? 0;
  return {
    value: account.value.krw + account.value.usd * r,
    cost: account.cost.krw + account.cost.usd * r,
    pnl: account.pnl.krw + account.pnl.usd * r,
    dayPnl: account.dayPnl.krw + account.dayPnl.usd * r,
  };
}

/** Shares as Toss counts them: whole, or a fraction of up to six decimals. */
export function sharesText(quantity: number): string {
  return `${quantity.toLocaleString('en-US', { maximumFractionDigits: 6 })}주`;
}
