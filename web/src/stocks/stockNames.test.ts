import { describe, expect, it } from 'vitest';
import { splitSymbols } from './stockNames.ts';
import { analysisHash } from './stocks.ts';

// Made-up names and symbols.
const names = new Map([['0DTF01', '가람 S&P500 (H)'], ['0DTF02', '가람']]);

describe('splitSymbols', () => {
  it('finds every named symbol of a line, also one written without a name', () => {
    expect(splitSymbols('가람 S&P500 (H)(0DTF01) 매수 10주 · 가람(0DTF02) 매도 2주 · ACM1', ['0DTF02', '0DTF01', 'ACM1'], names)).toEqual([
      { symbol: '0DTF01' }, ' 매수 10주 · ', { symbol: '0DTF02' }, ' 매도 2주 · ', { symbol: 'ACM1' },
    ]);
  });

  it('does not take a nameless symbol out of a longer word', () => {
    expect(splitSymbols('ACM12 매수 · ETF', ['ACM1', 'T'], names)).toEqual(['ACM12 매수 · ETF']);
    expect(splitSymbols('예정된 주문 없음', [], names)).toEqual(['예정된 주문 없음']);
  });
});

describe('analysisHash', () => {
  it('links stocks and ETFs, not a symbol the analysis screen would not take or read as the other market', () => {
    expect(analysisHash('0DTF01')).toBe('#/stock/0DTF01');
    expect(analysisHash('ACM1', 'US')).toBe('#/stock/ACM1');
    expect(analysisHash('ACM1', 'KR')).toBeNull();
    expect(analysisHash('acm 1')).toBeNull();
  });
});
