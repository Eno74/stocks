import { describe, expect, it } from 'vitest';
import {
  formatChangeRate,
  formatKrw,
  formatLargeAmount,
  formatMultiple,
  formatPointChange,
  formatSigned,
  formatUsd,
  stockLabel,
  toneAt,
} from './format.ts';

describe('stockLabel', () => {
  it('names a stock as 이름(코드), the code alone without a name', () => {
    expect(stockLabel('0DEMO1', '가람전자')).toBe('가람전자(0DEMO1)');
    expect(stockLabel('ACM1', ' Acme Robotics ')).toBe('Acme Robotics(ACM1)');
    expect(stockLabel('ACM1', undefined)).toBe('ACM1');
    expect(stockLabel('ACM1', '')).toBe('ACM1');
    expect(stockLabel('ACM1', 'ACM1')).toBe('ACM1');
  });
});

describe('number format rules', () => {
  it('signs changes with + and the true minus, and leaves zero unsigned', () => {
    expect(formatChangeRate(1.954)).toBe('+1.95%');
    expect(formatChangeRate(-0.31)).toBe('−0.31%');
    expect(formatChangeRate(-0.001)).toBe('0.00%');
    expect(formatChangeRate(null)).toBe('—');
    expect(formatPointChange(1.23)).toBe('+1.2%p');
    expect(formatPointChange(-0.04)).toBe('0.0%p');
    expect(formatSigned(-1234.5, 1)).toBe('−1,234.5');
  });

  it('colours a change by the value it shows, so one that rounds to zero stays grey', () => {
    expect(toneAt(0.004, 2)).toBe('flat');
    expect(toneAt(-0.004, 2)).toBe('flat');
    expect(toneAt(0.005, 2)).toBe('up');
    expect(toneAt(-0.04, 1)).toBe('flat');
    expect(toneAt(-0.05, 1)).toBe('down');
    expect(toneAt(-0.4, 0)).toBe('flat');
    expect(toneAt(0, 2)).toBe('flat');
    expect(toneAt(null, 2)).toBe('flat');
  });

  it('writes prices and multiples', () => {
    expect(formatKrw(94_100)).toBe('94,100원');
    expect(formatKrw(94_100, false)).toBe('94,100');
    expect(formatUsd(204.183)).toBe('$204.18');
    expect(formatMultiple(14.24)).toBe('14.2배');
    expect(formatMultiple(null)).toBe('—');
  });

  it('keeps about three significant digits in big amounts', () => {
    expect(formatLargeAmount(1.24e13, 'KRW')).toBe('12.4조');
    expect(formatLargeAmount(1_057_591_800_187_200, 'KRW')).toBe('1,058조');
    expect(formatLargeAmount(3.24e11, 'KRW')).toBe('3,240억');
    expect(formatLargeAmount(3.56e8, 'KRW')).toBe('3.56억');
    expect(formatLargeAmount(8.2e6, 'KRW')).toBe('820만');
    expect(formatLargeAmount(5000, 'KRW')).toBe('5,000원');
    expect(formatLargeAmount(4.82e10, 'USD')).toBe('$48.2B');
    expect(formatLargeAmount(4_978_150_432_000, 'USD')).toBe('$4.98T');
    expect(formatLargeAmount(56_200, 'USD')).toBe('$56.2K');
    expect(formatLargeAmount(789, 'USD')).toBe('$789');
  });

  it('moves an amount that rounds up into the next unit', () => {
    expect(formatLargeAmount(9.9996e11, 'KRW')).toBe('1.00조');
    expect(formatLargeAmount(99.97e8, 'KRW')).toBe('100억');
  });

  it('signs big amounts on request and always when negative', () => {
    expect(formatLargeAmount(-3.44e6, 'USD')).toBe('−$3.44M');
    expect(formatLargeAmount(3.5e10, 'KRW', true)).toBe('+350억');
    expect(formatLargeAmount(0, 'KRW', true)).toBe('0원');
  });
});
