import { expect, it } from 'vitest';
import { economyNamesOf, formatEconomyPeriod } from './economy.ts';
import type { EconomyIndicator } from './model.ts';

const ind = (name: string): EconomyIndicator => ({ category: '', name, value: 1, unit: '', period: '2025' });

it('picks one indicator per fragment in pick order', () => {
  const list = [ind('국고채수익률(3년)'), ind('국고채수익률(5년)'), ind('원/달러 환율(종가)'), ind('한국은행 기준금리')];
  expect(economyNamesOf(list)).toEqual(['한국은행 기준금리', '원/달러 환율(종가)', '국고채수익률(3년)']);
});

it('formats ECOS periods', () => {
  expect(formatEconomyPeriod('20251119')).toBe('2025.11.19');
  expect(formatEconomyPeriod('202510')).toBe('2025.10');
  expect(formatEconomyPeriod('2025Q3')).toBe('2025 3분기');
  expect(formatEconomyPeriod('2024')).toBe('2024');
});
