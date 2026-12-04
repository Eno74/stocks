import { describe, expect, it } from 'vitest';
import { formatSignedTradeValue, formatTradeValue, insiderCodeLabel, insiderNet, tradeCountText, windowLabel } from './insiderTrades.ts';

describe('insider trade text', () => {
  it('names Form 4 codes and keeps the DART reason', () => {
    expect(insiderCodeLabel({ form: '4', code: 'S' })).toBe('장내 매도');
    expect(insiderCodeLabel({ form: '4', code: 'F' })).toBe('세금 납부용 처분');
    expect(insiderCodeLabel({ form: '4', code: 'Q' })).toBe('코드 Q');
    expect(insiderCodeLabel({ form: 'elestock', code: '장내매수' })).toBe('장내매수');
    expect(insiderCodeLabel({ form: 'majorstock', code: '' })).toBe('보고서 순변동');
  });

  it('shortens amounts in each currency', () => {
    expect(formatTradeValue(1.23e12, 'KRW')).toBe('1.2조원');
    expect(formatTradeValue(3.5e10, 'KRW')).toBe('350억원');
    expect(formatTradeValue(3.56e8, 'KRW')).toBe('3.6억원');
    expect(formatTradeValue(8.2e6, 'KRW')).toBe('820만원');
    expect(formatTradeValue(5000, 'KRW')).toBe('5,000원');
    expect(formatTradeValue(3.44e6, 'USD')).toBe('$3.4M');
    expect(formatTradeValue(56_200, 'USD')).toBe('$56K');
    expect(formatTradeValue(789, 'USD')).toBe('$789');
    expect(formatSignedTradeValue(-3.44e6, 'USD')).toBe('−$3.4M');
    expect(formatSignedTradeValue(3.5e10, 'KRW')).toBe('+350억원');
    expect(formatSignedTradeValue(0, 'KRW')).toBe('0원');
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
