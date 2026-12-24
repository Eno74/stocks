// The owner's real Toss account as the account screen shows it (GET /api/trading/account): grouped and
// ordered as Toss's own holdings list is, 국내 주식 then 해외 주식, each by market value, its dollar
// amounts also in won at Toss's USD/KRW middle rate.
import type { TradingAccount, TradingAccountPosition } from '../lib/model.ts';
import { analysisHash } from './stocks.ts';

/**
 * One holding with its market value and profit in won (the same for a won stock, null for a dollar one
 * without a rate), and the hash of its stock analysis screen (analysisHash; null without one).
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
        href: analysisHash(position.symbol, market),
      }));
    const cost = account.cost[key];
    const pnl = account.pnl[key];
    return [{
      market, label, currency, rows, cost, value: account.value[key], pnl, rate: cost > 0 ? pnl / cost : null,
      valueKrw: inWon(account.value[key], currency), pnlKrw: inWon(pnl, currency),
    }];
  });
}

/**
 * The whole account in won: its market value, cost, profit and today's profit, and the profits over the cost
 * and over yesterday's value, all at the rate now; null without the rate its dollar stocks need. Toss's own
 * `pnlRate` and `dayRate` differ with dollar stocks: they take the won paid for the dollars.
 */
export interface AccountTotal {
  value: number | null;
  cost: number | null;
  pnl: number | null;
  dayPnl: number | null;
  rate: number | null;
  dayRate: number | null;
}

export function accountTotal(account: TradingAccount): AccountTotal {
  if (account.usdkrw === null && account.positions.some((p) => p.currency === 'USD')) {
    return { value: null, cost: null, pnl: null, dayPnl: null, rate: null, dayRate: null };
  }
  // Without dollar stocks the dollar sums are 0.
  const r = account.usdkrw ?? 0;
  const inWon = (amount: { krw: number; usd: number }) => amount.krw + amount.usd * r;
  const [value, cost, pnl, dayPnl] = [inWon(account.value), inWon(account.cost), inWon(account.pnl), inWon(account.dayPnl)];
  const before = value - dayPnl;
  return { value, cost, pnl, dayPnl, rate: cost > 0 ? pnl / cost : null, dayRate: before > 0 ? dayPnl / before : null };
}

/** Shares as Toss counts them: whole, or a fraction of up to six decimals. */
export function sharesText(quantity: number): string {
  return `${quantity.toLocaleString('en-US', { maximumFractionDigits: 6 })}주`;
}
