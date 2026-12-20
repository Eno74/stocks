import { describe, expect, it } from 'vitest';
import type { TradingHolding, TradingStatus } from '../lib/model.ts';
import {
  basicTax,
  compareAccounts,
  comprehensiveExtra,
  incomeProfile,
  isaEnds,
  paperMix,
  type TaxInputs,
} from './accountTax.ts';

// Every expected value below is worked out by hand in the comment above it (won, before rounding).

const foreign = { domestic: 0, foreign: 1, bond: 0 };
const domestic = { domestic: 1, foreign: 0, bond: 0 };
const inputs = (over: Partial<TaxInputs>): TaxInputs => ({
  monthly: 500_000, years: 3, annualReturn: 0.1, distributionShare: 0, weights: foreign, wage: 0,
  annuityAge: 'under70', isaCycle: 0, isaToPension: false, ...over,
});

describe('incomeProfile', () => {
  it('estimates the tax a wage leaves for the pension credit', () => {
    // 4,000만: 근로소득공제 750만 + 2,500만×15% = 1,125만, 국민연금 4,000만×4.75% = 190만,
    // 과세표준 4,000 − 1,125 − 150 − 190 = 2,535만, 산출 84만 + 1,135만×15% = 254.25만,
    // 근로소득세액공제 min(71.5만 + 124.25만×30%, 74만 − 700만×0.008 = 68.4만) = 68.4만, 표준 13만 → 172.85만.
    const p = incomeProfile(40_000_000);
    expect(p.taxBase).toBeCloseTo(25_350_000, 0);
    expect(p.decidedTax).toBeCloseTo(1_728_500, 0);
    expect(p.creditRate).toBe(0.15);
    expect(p.commoner).toBe(true);
    // 2,500만: 공제 900만, 국민연금 118.75만, 과세표준 1,331.25만, 산출 79.875만, 세액공제 55% 43.93125만, 표준 13만.
    expect(incomeProfile(25_000_000).decidedTax).toBeCloseTo(229_437.5, 0);
    // 1,000만: 과세표준 252.5만, 산출 15.15만, 세액공제 8.3325만과 표준 13만이 넘어 0.
    expect(incomeProfile(10_000_000).decidedTax).toBe(0);
    // No income: no tax, no 서민형.
    expect(incomeProfile(0)).toMatchObject({ taxBase: 0, decidedTax: 0, commoner: false });
    // Above 5,500만 the credit rate is 12%, above 5,000만 no 서민형.
    expect(incomeProfile(55_000_000)).toMatchObject({ creditRate: 0.15, commoner: false });
    expect(incomeProfile(70_000_000).creditRate).toBe(0.12);
  });

  it('applies the progressive rates bracket by bracket', () => {
    expect(basicTax(14_000_000)).toBeCloseTo(840_000);
    expect(basicTax(60_000_000)).toBeCloseTo(6_240_000 + 2_400_000);
    expect(basicTax(-1)).toBe(0);
  });
});

describe('comprehensiveExtra', () => {
  it('taxes financial income above 2,000만 at the progressive rate, never below the withholding', () => {
    // Other base 5,000만, 3,000만 of dividends: basicTax(6,000만) 864만 + 2,000만×14% 280만 = 1,144만;
    // less basicTax(5,000만) 624만 and the 14% withheld 420만 = 100만, with the local tax 110만.
    expect(comprehensiveExtra(30_000_000, 50_000_000)).toBeCloseTo(1_100_000, 0);
    // No other income: 3,000만 above the threshold costs 474만 + 280만 = 754만 < 14% of 5,000만, nothing more.
    expect(comprehensiveExtra(50_000_000, 0)).toBe(0);
    // 1억: basicTax(8,000만) 1,344만 + 280만 − 1,400만 = 224만 → 246.4만.
    expect(comprehensiveExtra(100_000_000, 0)).toBeCloseTo(2_464_000, 0);
    expect(comprehensiveExtra(20_000_000, 100_000_000)).toBe(0);
  });
});

describe('compareAccounts', () => {
  it('example 1: three years of a foreign equity ETF without distributions, a student', () => {
    // 600만 a year at 10%: 660만, 1,386만, 2,184.6만; paid 1,800만, gain 384.6만.
    const c = compareAccounts(inputs({}));
    expect(c).not.toBeNull();
    if (c === null) return;
    // General: the gain is a dividend at the sale, 15.4% = 592,284.
    expect(c.general.final).toBeCloseTo(21_253_716, 0);
    expect(c.general.tax).toBeCloseTo(592_284, 0);
    // ISA 일반형 at its third year: (384.6만 − 200만) × 9.9% = 182,754.
    expect(c.isa.final).toBeCloseTo(21_663_246, 0);
    expect(c.isa.early).toBe(false);
    // A student cannot open the 서민형, and a pension needs five years.
    expect(c.isaCommoner).toBeNull();
    expect(c.pensionAnnuity).toBeNull();
    // Closing the pension: no credit, so the principal comes out untaxed and the gain pays 16.5% = 634,590.
    expect(c.pensionCancel.final).toBeCloseTo(21_211_410, 0);
    expect(c.pensionCancel.credit).toBe(0);
  });

  it('example 2: a domestic equity ETF’s gain is untaxed except in the pension', () => {
    const c = compareAccounts(inputs({ weights: domestic }));
    expect(c?.general.final).toBeCloseTo(21_846_000, 0);
    expect(c?.general.tax).toBe(0);
    expect(c?.isa.final).toBeCloseTo(21_846_000, 0);
    expect(c?.pensionCancel.final).toBeCloseTo(21_211_410, 0);
  });

  it('example 3: distributions are taxed each year in the general account and once in the ISA', () => {
    // Half the 10% paid out. ISA: the distributions (30만, 63만, 99.3만 = 192.3만) stay under 200만: 2,184.6만, no tax.
    // General: year 1 600만 → 630만 + 30만×84.6% = 655.38만 (tax 4.62만); year 2 1,255.38만 → 1,318.149만
    // + 62.769만×84.6% = 1,371.251574만 (tax 9.666426만); year 3 1,971.251574만 → 2,069.8141527만
    // + 98.5625787만×84.6% = 2,153.1980943만 (tax 15.1786371만). A domestic fund's gain is not taxed at the sale.
    const c = compareAccounts(inputs({ weights: domestic, distributionShare: 0.5 }));
    expect(c?.isa.final).toBeCloseTo(21_846_000, 0);
    expect(c?.isa.tax).toBeCloseTo(0, 0);
    expect(c?.general.final).toBeCloseTo(21_531_980.943, 0);
    expect(c?.general.tax).toBeCloseTo(294_650.631, 0);
  });

  it('example 4: the pension credit, and what it costs at a pension or a closing', () => {
    // 총급여 4,000만, 600만 a year for five years at 0%: 90만 credit a year within the 172.85만 tax, 99만 with
    // the local tax, 495만 in all. Every won was credited, so all 3,000만 is taxed when it comes out.
    const c = compareAccounts(inputs({ wage: 40_000_000, years: 5, annualReturn: 0 }));
    expect(c?.pensionAnnuity?.credit).toBeCloseTo(4_950_000, 0);
    // As a pension before 70: 300만 a year, under 1,500만, 5.5% = 165만 → 3,000 − 165 + 495 = 3,330만.
    expect(c?.pensionAnnuity?.final).toBeCloseTo(33_300_000, 0);
    expect(c?.pensionAnnuity?.separate).toBe(false);
    // Closed: 16.5% takes the credit back.
    expect(c?.pensionCancel.final).toBeCloseTo(30_000_000, 0);
    expect(c?.general.final).toBeCloseTo(30_000_000, 0);
    // 총급여 2,500만: the credit stops at the 229,437.5 tax, 1,529,583.33 of each year's payment is credited;
    // 5.5% on 7,647,916.67 credited = 420,635.42, credit 252,381.25 × 5 = 1,261,906.25.
    const low = compareAccounts(inputs({ wage: 25_000_000, years: 5, annualReturn: 0 }));
    expect(low?.pensionAnnuity?.final).toBeCloseTo(30_000_000 - 420_635.42 + 1_261_906.25, 0);
  });

  it('example 5: a large general-account sale joins the progressive rates; the ISA takes 2,000만 a year', () => {
    // 총급여 1억 (과세표준 7,999.37만), 6,000만 doubled in a year. General: gain 6,000만, 15.4% = 924만;
    // basicTax(11,999.37만) 2,655.7795만 + 280만 − basicTax(7,999.37만) 1,343.8488만 − 840만 = 751.9307만 → ×1.1.
    const c = compareAccounts(inputs({ monthly: 5_000_000, years: 1, annualReturn: 1, wage: 100_000_000 }));
    expect(c?.general.final).toBeCloseTo(120_000_000 - 9_240_000 - 8_271_237.7, 0);
    expect(c?.general.comprehensiveYears).toBe(1);
    // ISA: 2,000만 in, closed within a year, 15.4% of its 2,000만 gain; 4,000만 over the limit in a general
    // account: gain 4,000만, 616만 withheld, (1,955.7795만 + 280만 − 1,343.8488만 − 560만) × 1.1 = 365.12377만.
    expect(c?.isa.overflow).toBe(40_000_000);
    expect(c?.isa.early).toBe(true);
    expect(c?.isa.final).toBeCloseTo(36_920_000 + 80_000_000 - 6_160_000 - 3_651_237.7, 0);
  });

  it('example 6: a new ISA every three years gets the exemption again', () => {
    // 120만 a year at 10%: year 3 436.92만, net 76.92만 untaxed, into a new ISA with year 4's 120만:
    // 612.612만, 805.8732만, 1,018.46052만; its net 221.54052만 − 200만 at 9.9% = 21,325.11.
    const rolled = compareAccounts(inputs({ monthly: 100_000, years: 6, isaCycle: 3 }));
    expect(rolled?.isa.accounts).toBe(2);
    expect(rolled?.isa.final).toBeCloseTo(10_184_605.2 - 21_325.1148, 0);
    // One ISA: net 298.46052만, (298.46052만 − 200만) × 9.9% = 97,475.91.
    const one = compareAccounts(inputs({ monthly: 100_000, years: 6 }));
    expect(one?.isa.final).toBeCloseTo(10_184_605.2 - 97_475.9148, 0);
  });

  it('example 7: moving the matured ISA to the pension adds a credit and a pension tax later', () => {
    // 총급여 4,000만, example 1's ISA: 21,663,246 moved. Credit base 600만 + min(10%, 300만) = 816.63246만,
    // × 15% = 1,224,948.69 within the tax, × 1.1 = 1,347,443.56; later 5.5% on 8,166,324.6 = 449,147.85.
    const c = compareAccounts(inputs({ wage: 40_000_000, isaToPension: true }));
    expect(c?.isa.transfer?.credit).toBeCloseTo(1_347_443.559, 0);
    expect(c?.isa.transfer?.laterTax).toBeCloseTo(449_147.853, 0);
    expect(c?.isa.final).toBeCloseTo(21_663_246 + 1_347_443.559 - 449_147.853, 0);
    // The 서민형 exempts the whole 384.6만 and moves 2,184.6만: base 818.46만, credit 1,350,459, later 450,153.
    expect(c?.isaCommoner?.final).toBeCloseTo(21_846_000 + 1_350_459 - 450_153, 0);
    // A one-year ISA has not matured: nothing moves.
    expect(compareAccounts(inputs({ wage: 40_000_000, isaToPension: true, years: 1 }))?.isa.transfer).toBeNull();
  });

  it('needs weights that add up to something', () => {
    expect(compareAccounts(inputs({ weights: { domestic: 0, foreign: 0, bond: 0 } }))).toBeNull();
  });
});

it('closes an ISA every cycle, the remainder joining the last', () => {
  expect(isaEnds(10, 0)).toEqual([10]);
  expect(isaEnds(2, 3)).toEqual([2]);
  expect(isaEnds(7, 3)).toEqual([3, 7]);
  expect(isaEnds(9, 3)).toEqual([3, 6, 9]);
});

it('sorts the paper holdings into classes by their fund type', () => {
  const holding = (symbol: string, fund: TradingHolding['fund'], value: number | null, cost = 0, currency: 'KRW' | 'USD' = 'KRW') =>
    ({ symbol, currency, quantity: 1, avgPrice: 0, cost, price: null, value, unrealized: null, fund });
  // Made-up values.
  const status = {
    sleeves: [
      { id: 'dca', holdings: [holding('360750', 'foreign_equity', 500)] },
      { id: 'cash', holdings: [holding('153130', 'bond', 250)] },
      { id: 'momentum', holdings: [holding('069500', 'domestic_equity', null, 150), holding('360750', 'foreign_equity', 50)] },
      { id: 'judgment', holdings: [holding('0STOCK', '', 50), holding('ACM1', '', 999, 0, 'USD')] },
    ],
  } as unknown as TradingStatus;
  const mix = paperMix(status);
  expect(mix.weights).toEqual({ domestic: 20, foreign: 55, bond: 25 });
  expect(mix.parts.find((p) => p.symbol === '0STOCK')).toMatchObject({ cls: 'domestic', single: true });
  expect(mix.parts.find((p) => p.symbol === 'ACM1')?.cls).toBeNull();
  expect(paperMix({ sleeves: [] } as unknown as TradingStatus).weights).toBeNull();
});
