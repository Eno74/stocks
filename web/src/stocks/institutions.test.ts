import { describe, expect, it } from 'vitest';
import type { InstitutionHolding, InstitutionManager } from './model.ts';
import {
  formatPoints,
  formatWeight,
  holdingLabel,
  securityLabel,
  holdingSizeText,
  lagDays,
  shareChangeText,
  watchlistPositions,
  weightChange,
} from './institutions.ts';

function holding(over: Partial<InstitutionHolding>): InstitutionHolding {
  return {
    issuer: 'SAMPLE CORP', class: 'COM', cusip: '000000AA0', putCall: '', symbols: [], rank: 1, shares: 100, shareType: 'SH',
    value: 1000, weights: [0.1, 0.08], prevShares: 80, change: 'added', ...over,
  };
}

function manager(cik: number, name: string, holdings: InstitutionHolding[], exited: InstitutionHolding[] = []): InstitutionManager {
  return {
    cik, name, status: 'ok', fetchedAt: null, pending: 0, nextPeriod: null, nextDue: null, quarters: [], holdings, exited,
  };
}

describe('13F holdings text', () => {
  it('shows weights and their change in points', () => {
    expect(formatWeight(0.1234)).toBe('12.3%');
    expect(formatWeight(null)).toBe('—');
    expect(weightChange({ weights: [0.12, 0.1] })).toBeCloseTo(0.02);
    expect(weightChange({ weights: [0.05, null] })).toBeCloseTo(0.05);
    expect(weightChange({ weights: [null, 0.03] })).toBeCloseTo(-0.03);
    expect(weightChange({ weights: [0.05] })).toBeNull();
    expect(formatPoints(0.0123)).toBe('+1.2%p');
    expect(formatPoints(-0.004)).toBe('−0.4%p');
    expect(formatPoints(0.0001)).toBe('0.0%p');
  });

  it('tells how the shares moved', () => {
    expect(shareChangeText({ change: 'new', shares: 10, prevShares: null })).toBe('신규');
    expect(shareChangeText({ change: 'exited', shares: 0, prevShares: 30 })).toBe('전량 매도');
    expect(shareChangeText({ change: 'same', shares: 30, prevShares: 30 })).toBe('그대로');
    expect(shareChangeText({ change: 'added', shares: 112, prevShares: 100 })).toBe('+12%');
    expect(shareChangeText({ change: 'reduced', shares: 70, prevShares: 100 })).toBe('−30%');
    expect(shareChangeText({ change: 'reduced', shares: 995, prevShares: 1000 })).toBe('−0.5%');
    expect(shareChangeText({ change: '', shares: 10, prevShares: null })).toBe('');
  });

  it('counts the delay from the quarter end and labels the security', () => {
    expect(lagDays('2026-09-30', '2026-11-16')).toBe(47);
    expect(lagDays('2026-12-31', '2027-02-14')).toBe(45);
    expect(holdingLabel({ issuer: 'ALPHABET INC', class: 'CAP STK CL C', putCall: '' })).toBe('ALPHABET INC · CAP STK CL C');
    expect(holdingLabel({ issuer: 'APPLE INC', class: 'COM', putCall: 'put' })).toBe('APPLE INC · COM · 풋옵션');
    expect(securityLabel({ class: '', putCall: 'call' })).toBe('콜옵션');
    expect(holdingLabel({ issuer: 'SAMPLE CORP', class: '', putCall: '' })).toBe('SAMPLE CORP');
    expect(holdingSizeText({ shares: 1200, shareType: 'SH' })).toBe('1,200주');
    expect(holdingSizeText({ shares: 2_500_000, shareType: 'PRN' })).toBe('$2.50M 원금');
  });

  it('lists the watchlist positions across managers, held by weight before the sold-out ones', () => {
    const a = manager(1, 'A', [
      holding({ issuer: 'APPLE INC', symbols: ['AAPL'], weights: [0.05, 0.04] }),
      holding({ issuer: 'OTHER CORP', symbols: [], weights: [0.5, 0.5] }),
      holding({ issuer: 'ALPHABET INC', symbols: ['GOOGL', 'GOOG'], weights: [0.2, null], change: 'new' }),
    ], [holding({ issuer: 'OCCIDENTAL PETE CORP', symbols: ['OXY'], weights: [null, 0.3], change: 'exited' })]);
    const b = manager(2, 'B', [holding({ issuer: 'APPLE INC', symbols: ['AAPL'], weights: [0.1, 0.1] })]);
    expect(watchlistPositions([a, b]).map((p) => `${p.symbol} ${p.manager}`)).toEqual([
      'GOOGL A', 'GOOG A', 'AAPL B', 'AAPL A', 'OXY A',
    ]);
  });
});
