import { describe, expect, it } from 'vitest';
import { insiderCodeLabel, insiderNet, tradeCountText, windowLabel } from './insiderTrades.ts';

describe('insider trade text', () => {
  it('names Form 4 codes and keeps the DART reason', () => {
    expect(insiderCodeLabel({ form: '4', code: 'S' })).toBe('장내 매도');
    expect(insiderCodeLabel({ form: '4', code: 'F' })).toBe('세금 납부용 처분');
    expect(insiderCodeLabel({ form: '4', code: 'Q' })).toBe('코드 Q');
    expect(insiderCodeLabel({ form: 'elestock', code: '장내매수' })).toBe('장내매수');
    expect(insiderCodeLabel({ form: 'majorstock', code: '' })).toBe('보고서 순변동');
  });

  it('nets buying against selling', () => {
    const summary = {
      days: 90, buys: 1, sells: 2, buyers: 1, sellers: 2,
      boughtShares: 500, soldShares: 1778, boughtValue: 35_600_000, soldValue: 53_455_300, unpriced: 0,
    };
    expect(insiderNet(summary)).toEqual({ shares: -1278, value: -17_855_300 });
    expect(tradeCountText(2, 1)).toBe('2건 · 1명');
    expect(tradeCountText(0, 0)).toBe('없음');
    expect(windowLabel(90)).toBe('최근 90일');
    expect(windowLabel(365)).toBe('최근 1년');
  });
});
