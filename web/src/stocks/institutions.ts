// 13F institutional holdings card (#34): weights, changes and the watchlist's positions.
import type { InstitutionHolding, InstitutionManager } from './model.ts';
import { formatShares } from './flows.ts';
import { formatTradeValue } from './insiderTrades.ts';

const ONE_DIGIT = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 1, maximumFractionDigits: 1 });
const DAY_MS = 86_400_000;

/** A weight of the reported total: 12.3%, 0.1%; "—" for null. */
export function formatWeight(weight: number | null): string {
  return weight === null ? '—' : `${ONE_DIGIT.format(weight * 100)}%`;
}

/**
 * The weight change against the quarter before, as a fraction: a new position counts from 0, one sold out
 * goes to 0; null when there is no quarter before.
 */
export function weightChange(holding: Pick<InstitutionHolding, 'weights'>): number | null {
  if (holding.weights.length < 2) return null;
  return (holding.weights[0] ?? 0) - (holding.weights[1] ?? 0);
}

/** A weight change in percentage points: +1.2%p, −0.4%p, 0.0%p. */
export function formatPoints(change: number): string {
  const text = ONE_DIGIT.format(Math.abs(change) * 100);
  if (text === ONE_DIGIT.format(0)) return `${text}%p`;
  return `${change > 0 ? '+' : '−'}${text}%p`;
}

/** The share count against the quarter before in words: 신규, 전량 매도, 그대로, +12%, −30%; '' without a quarter before. */
export function shareChangeText(holding: Pick<InstitutionHolding, 'change' | 'shares' | 'prevShares'>): string {
  switch (holding.change) {
    case 'new':
      return '신규';
    case 'exited':
      return '전량 매도';
    case 'same':
      return '그대로';
    case '':
      return '';
  }
  const prev = holding.prevShares;
  if (prev === null || prev === 0) return '신규';
  const pct = ((holding.shares - prev) / prev) * 100;
  const text = Math.abs(pct) < 1 ? ONE_DIGIT.format(Math.abs(pct)) : Math.round(Math.abs(pct)).toString();
  return `${pct > 0 ? '+' : '−'}${text}%`;
}

/** Days from the quarter's end to the filing date. */
export function lagDays(period: string, filed: string): number {
  return Math.round((Date.parse(`${filed}T00:00:00Z`) - Date.parse(`${period}T00:00:00Z`)) / DAY_MS);
}

/** The class and option side of a position: "CAP STK CL C", "COM · 풋옵션". */
export function securityLabel(holding: Pick<InstitutionHolding, 'class' | 'putCall'>): string {
  const parts = holding.class === '' ? [] : [holding.class];
  if (holding.putCall !== '') parts.push(holding.putCall === 'put' ? '풋옵션' : '콜옵션');
  return parts.join(' · ');
}

/** The security of a position with its issuer: "ALPHABET INC · CAP STK CL C", "APPLE INC · COM · 풋옵션". */
export function holdingLabel(holding: Pick<InstitutionHolding, 'issuer' | 'class' | 'putCall'>): string {
  const security = securityLabel(holding);
  return security === '' ? holding.issuer : `${holding.issuer} · ${security}`;
}

/** A position's size: shares (1,200주, 3만 주) or a principal amount ($1.2M 원금). */
export function holdingSizeText(holding: Pick<InstitutionHolding, 'shares' | 'shareType'>): string {
  return holding.shareType === 'PRN' ? `${formatTradeValue(holding.shares, 'USD')} 원금` : formatShares(holding.shares);
}

/** One watchlist position of one manager. */
export interface WatchlistPosition {
  symbol: string;
  cik: number;
  manager: string;
  holding: InstitutionHolding;
}

/**
 * The watchlist symbols the managers reported: one row per symbol and position, held ones by weight
 * (largest first), then the ones sold out since the quarter before.
 */
export function watchlistPositions(managers: readonly InstitutionManager[]): WatchlistPosition[] {
  const held: WatchlistPosition[] = [];
  const exited: WatchlistPosition[] = [];
  for (const m of managers) {
    for (const [list, into] of [[m.holdings, held], [m.exited, exited]] as const) {
      for (const holding of list) {
        for (const symbol of holding.symbols) into.push({ symbol, cik: m.cik, manager: m.name, holding });
      }
    }
  }
  held.sort((a, b) => (b.holding.weights[0] ?? 0) - (a.holding.weights[0] ?? 0));
  exited.sort((a, b) => (b.holding.weights[1] ?? 0) - (a.holding.weights[1] ?? 0));
  return [...held, ...exited];
}
