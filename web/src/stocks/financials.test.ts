import { describe, expect, it } from 'vitest';
import { financialCell, financialChange, financialChangeText, financialColumns, financialValue, yearEarlier } from './financials.ts';
import type { ValuationStatement } from './model.ts';

function quarter(end: string, revenue: number | null, operatingIncome: number | null = null, netIncome: number | null = null, equity: number | null = null): ValuationStatement {
  return { end, filed: end, revenue, operatingIncome, netIncome, equity };
}

const ends = ['2023-03-31', '2023-06-30', '2023-09-30', '2023-12-31', '2024-03-31', '2024-06-30', '2024-09-30', '2024-12-31',
  '2025-03-31', '2025-06-30', '2025-09-30', '2025-12-31', '2026-03-31', '2026-06-30', '2026-09-30'];

describe('financials table', () => {
  it('shows the three years before the newest one, then the newest year’s last two quarters', () => {
    const columns = financialColumns(ends.map((end) => quarter(end, 1)));
    expect(columns.map((c) => c.label)).toEqual(['2023', '2024', '2025', '26.2Q', '26.3Q']);
    expect(columns[2]?.statement.end).toBe('2025-12-31');
  });

  it('takes the last stored quarter of a year with a gap, and one quarter early in the year', () => {
    const stored = ['2022-12-31', '2023-09-30', '2025-12-31', '2026-03-31'].map((end) => quarter(end, 1));
    expect(financialColumns(stored).map((c) => c.label)).toEqual(['2023', '2025', '26.1Q']);
    expect(financialColumns([])).toEqual([]);
  });

  it('compares with the same quarter a year before, in percent for amounts and points for ratios', () => {
    const before = quarter('2025-09-30', 1000, 100, 50, 500);
    const now = quarter('2026-09-30', 1200, 180, 90, 600);
    expect(yearEarlier([before, quarter('2026-06-30', 1100), now])).toBe(before);
    expect(yearEarlier([quarter('2026-06-30', 1), now])).toBeNull();
    expect(financialChange(now, before, 'revenue', false)).toBeCloseTo(20);
    // 15% margin against 10%, ROE 15% against 10%.
    expect(financialChange(now, before, 'operatingMargin', true)).toBeCloseTo(5);
    expect(financialChange(now, before, 'roe', true)).toBeCloseTo(5);
    // Out of a loss there is no rate.
    expect(financialChange(now, quarter('2025-09-30', 1000, -10), 'operatingIncome', false)).toBeNull();
    expect(financialChange(now, null, 'revenue', false)).toBeNull();
  });

  it('leaves a ratio out when an input is missing or the base is not positive', () => {
    expect(financialValue(quarter('2026-09-30', null, 10), 'operatingMargin')).toBeNull();
    expect(financialValue(quarter('2026-09-30', 100, 10, 5, -20), 'roe')).toBeNull();
  });

  it('writes amounts in 억원 or millions of dollars and ratios with one decimal', () => {
    expect(financialCell(1_824_000_000_000, false, 'KRW')).toBe('18,240');
    expect(financialCell(-123_400_000, false, 'USD')).toBe('−123');
    expect(financialCell(12.04, true, 'KRW')).toBe('12.0%');
    expect(financialCell(null, true, 'KRW')).toBe('—');
    expect(financialChangeText(12.36, false)).toBe('+12.4%');
    expect(financialChangeText(-1.04, true)).toBe('−1.0%p');
  });
});
