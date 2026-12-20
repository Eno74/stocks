// The account tax comparison (docs/account-tax.md): the same monthly saving in a general account, an ISA
// and a pension savings account (연금저축), each taxed by the law in force in 2026. Pure functions; the
// screen (AccountTaxScreen.tsx) computes in the browser and nothing is sent to the server.
import type { TradingStatus } from '../lib/model.ts';

/** How a fund's trading gain is taxed: a KRX equity fund's is not; a foreign equity, bond or commodity fund's is a dividend. */
export type AssetClass = 'domestic' | 'foreign' | 'bond';
export const ASSET_CLASSES: readonly AssetClass[] = ['domestic', 'foreign', 'bond'];
/** The classes whose trading gain (the rise of the fund's tax base price) is taxed as a dividend. */
const GAIN_TAXED: readonly AssetClass[] = ['foreign', 'bond'];

const MAN = 10_000;

/** The 2026 rules the comparison applies, each with its source in docs/account-tax.md. Rates are of the income tax alone. */
export const RULES = {
  /** 개인지방소득세: 10% of the income tax, on top of every rate below. */
  local: 0.1,
  /** 배당소득 원천징수(소득세법 129조): fund distributions and a taxed fund's trading gain. */
  dividend: 0.14,
  /** 금융소득종합과세 기준(소득세법 14조): interest and dividends of a year above it join the progressive rates. */
  comprehensive: 2_000 * MAN,
  isa: {
    annual: 2_000 * MAN,
    total: 10_000 * MAN,
    exempt: 200 * MAN,
    /** 서민형: 총급여 5,000만 원 이하의 근로자. */
    exemptCommoner: 400 * MAN,
    commonerWage: 5_000 * MAN,
    /** 비과세 한도를 넘는 순이익(조특법 91조의18). */
    rate: 0.09,
    /** 의무가입기간: an earlier termination pays back the relief (the dividend rate on the whole net income). */
    minYears: 3,
  },
  pension: {
    /** 연금계좌 납입한도(연금저축과 IRP 합계). */
    annual: 1_800 * MAN,
    /** 연금저축 세액공제 대상 한도(소득세법 59조의3). */
    creditBase: 600 * MAN,
    creditRate: 0.15,
    creditRateHigh: 0.12,
    /** Above this 총급여 the credit rate is creditRateHigh. */
    creditWage: 5_500 * MAN,
    /** 연금외수령(중도 해지): 기타소득. */
    other: 0.15,
    /** 연금소득 by age at receipt. */
    annuity: { under70: 0.05, from70: 0.04, from80: 0.03 },
    /** 사적연금 분리과세 기준: a year's taxed pension above it is taxed at `other` (the 16.5% choice) here. */
    separateLimit: 1_500 * MAN,
    /** A pension is paid from 55 once the account is five years old. */
    minYears: 5,
    /** The payout this comparison assumes: the balance in equal parts over ten years, no growth. */
    payoutYears: 10,
    /** ISA 만기 자금 이전: the credit base grows by 10% of the amount moved, at most 300만 원. */
    transferShare: 0.1,
    transferCap: 300 * MAN,
  },
  wage: {
    /** 본인 기본공제. */
    personal: 150 * MAN,
    /** 국민연금 근로자 부담(보험료율 9.5%의 절반), on pay up to the monthly ceiling (2026.7). */
    nationalPension: 0.0475,
    nationalPensionCeiling: 659 * MAN,
    /** 표준세액공제(특별소득·세액공제를 받지 않는 근로자). */
    standardCredit: 13 * MAN,
  },
} as const;

/** A rate of the income tax with the local income tax added: 0.14 is 15.4%. */
export const withLocal = (rate: number) => rate * (1 + RULES.local);

// ---- the owner's income ----

export type AnnuityAge = keyof typeof RULES.pension.annuity;

export interface IncomeChoice {
  id: string;
  label: string;
  /** 총급여 a year; 0 without income. */
  wage: number;
}

/** The incomes the screen offers: none (a student), then wage bands at the rules' edges. */
export const INCOMES: readonly IncomeChoice[] = [
  { id: 'none', label: '소득 없음(학생)', wage: 0 },
  { id: 'w1000', label: '총급여 1,000만 원(아르바이트)', wage: 1_000 * MAN },
  { id: 'w2500', label: '총급여 2,500만 원', wage: 2_500 * MAN },
  { id: 'w4000', label: '총급여 4,000만 원', wage: 4_000 * MAN },
  { id: 'w5000', label: '총급여 5,000만 원(서민형 ISA 상한)', wage: 5_000 * MAN },
  { id: 'w5500', label: '총급여 5,500만 원(공제율 16.5% 상한)', wage: 5_500 * MAN },
  { id: 'w7000', label: '총급여 7,000만 원', wage: 7_000 * MAN },
  { id: 'w10000', label: '총급여 1억 원', wage: 10_000 * MAN },
];

/** 기본세율(소득세법 55조) on a tax base. */
export function basicTax(base: number): number {
  const brackets: readonly [number, number, number][] = [
    // [upper bound, tax at the lower bound, rate]
    [1_400 * MAN, 0, 0.06],
    [5_000 * MAN, 84 * MAN, 0.15],
    [8_800 * MAN, 624 * MAN, 0.24],
    [15_000 * MAN, 1_536 * MAN, 0.35],
    [30_000 * MAN, 3_706 * MAN, 0.38],
    [50_000 * MAN, 9_406 * MAN, 0.40],
    [100_000 * MAN, 17_406 * MAN, 0.42],
    [Number.POSITIVE_INFINITY, 38_406 * MAN, 0.45],
  ];
  if (base <= 0) return 0;
  let lower = 0;
  for (const [upper, at, rate] of brackets) {
    if (base <= upper) return at + (base - lower) * rate;
    lower = upper;
  }
  return 0;
}

/** 근로소득공제(소득세법 47조), at most 2,000만 원. */
function earnedDeduction(wage: number): number {
  const d = wage <= 500 * MAN ? wage * 0.7
    : wage <= 1_500 * MAN ? 350 * MAN + (wage - 500 * MAN) * 0.4
    : wage <= 4_500 * MAN ? 750 * MAN + (wage - 1_500 * MAN) * 0.15
    : wage <= 10_000 * MAN ? 1_200 * MAN + (wage - 4_500 * MAN) * 0.05
    : 1_475 * MAN + (wage - 10_000 * MAN) * 0.02;
  return Math.min(d, 2_000 * MAN);
}

/** 근로소득세액공제(소득세법 59조): 55% of the tax up to 130만 원, 30% above, within a limit that falls with the wage. */
function earnedCredit(tax: number, wage: number): number {
  const credit = tax <= 130 * MAN ? tax * 0.55 : 71.5 * MAN + (tax - 130 * MAN) * 0.3;
  const limit = wage <= 3_300 * MAN ? 74 * MAN
    : wage <= 7_000 * MAN ? Math.max(66 * MAN, 74 * MAN - (wage - 3_300 * MAN) * 0.008)
    : wage <= 12_000 * MAN ? Math.max(50 * MAN, 66 * MAN - (wage - 7_000 * MAN) * 0.5)
    : Math.max(20 * MAN, 50 * MAN - (wage - 12_000 * MAN) * 0.5);
  return Math.min(credit, limit);
}

export interface IncomeProfile {
  wage: number;
  /** 종합소득 과세표준 of the wage. */
  taxBase: number;
  /** The year's income tax before the pension credit: the most a credit can take off. */
  decidedTax: number;
  /** 연금계좌 세액공제율 of the income tax (15% or 12%). */
  creditRate: number;
  /** May open the 서민형 ISA. */
  commoner: boolean;
}

/**
 * The tax of a wage, estimated as a single worker with no other deduction would owe: 근로소득공제, 본인
 * 기본공제, the national pension contribution, 근로소득세액공제 and 표준세액공제. Without a wage both are 0.
 */
export function incomeProfile(wage: number): IncomeProfile {
  const w = RULES.wage;
  const pensionPaid = Math.min(wage, w.nationalPensionCeiling * 12) * w.nationalPension;
  const taxBase = wage <= 0 ? 0 : Math.max(0, wage - earnedDeduction(wage) - w.personal - pensionPaid);
  const tax = basicTax(taxBase);
  const decidedTax = wage <= 0 ? 0 : Math.max(0, tax - earnedCredit(tax, wage) - w.standardCredit);
  return {
    wage,
    taxBase,
    decidedTax,
    creditRate: wage > RULES.pension.creditWage ? RULES.pension.creditRateHigh : RULES.pension.creditRate,
    commoner: wage > 0 && wage <= RULES.isa.commonerWage,
  };
}

/**
 * The extra tax (with the local tax) when a year's financial income passes the 2,000만 원 threshold: the
 * larger of the progressive tax on the part above it and the withholding rate on all of it (비교과세),
 * less the withholding already paid. otherBase is the year's other 종합소득 과세표준.
 */
export function comprehensiveExtra(financial: number, otherBase: number): number {
  const t = RULES.comprehensive;
  if (financial <= t) return 0;
  const base = basicTax(otherBase);
  const progressive = basicTax(otherBase + financial - t) + t * RULES.dividend;
  return Math.max(0, progressive - base - financial * RULES.dividend) * (1 + RULES.local);
}

// ---- the simulation ----

export interface TaxInputs {
  /** Won a month; the year's twelve months go in at the start of the year. */
  monthly: number;
  years: number;
  /** Expected total return a year, a fraction. */
  annualReturn: number;
  /** The part of a positive return paid out as distributions, a fraction; the rest is the price's rise. */
  distributionShare: number;
  /** Shares of the saving by class; they need not add up to 1. */
  weights: Readonly<Record<AssetClass, number>>;
  wage: number;
  annuityAge: AnnuityAge;
  /** Close each ISA after this many years and put the money in a new one; 0 keeps one ISA. */
  isaCycle: number;
  /** Move the last ISA's balance to the pension account at its maturity (ISA 만기 연금 이전). */
  isaToPension: boolean;
}

type ByClass = Record<AssetClass, number>;
const zeros = (): ByClass => ({ domestic: 0, foreign: 0, bond: 0 });
const sum = (v: Readonly<ByClass>) => v.domestic + v.foreign + v.bond;

/** The weights scaled to add up to 1; null when they add up to nothing. */
export function normalizedWeights(w: Readonly<ByClass>): ByClass | null {
  const total = sum(w);
  if (!(total > 0) || ASSET_CLASSES.some((c) => w[c] < 0)) return null;
  return { domestic: w.domestic / total, foreign: w.foreign / total, bond: w.bond / total };
}

/** The holdings of one account by class: market value and cost (what the taxed gain is measured from). */
class Ledger {
  value = zeros();
  basis = zeros();

  deposit(amount: number, w: Readonly<ByClass>): void {
    for (const c of ASSET_CLASSES) {
      this.value[c] += amount * w[c];
      this.basis[c] += amount * w[c];
    }
  }

  /** One year: the price moves, and the distributions it pays are returned to be taxed and reinvested. */
  grow(r: number, share: number): ByClass {
    const paid = Math.max(r, 0) * share;
    const d = zeros();
    for (const c of ASSET_CLASSES) {
      d[c] = this.value[c] * paid;
      this.value[c] *= 1 + r - paid;
    }
    return d;
  }

  reinvest(amounts: Readonly<ByClass>): void {
    for (const c of ASSET_CLASSES) {
      this.value[c] += amounts[c];
      this.basis[c] += amounts[c];
    }
  }

  total(): number {
    return sum(this.value);
  }

  /** The trading gain taxed as a dividend: each taxed class's rise over its cost, a loss counting as none. */
  taxedGain(): number {
    return GAIN_TAXED.reduce((s, c) => s + Math.max(0, this.value[c] - this.basis[c]), 0);
  }
}

/** A general account: distributions taxed when paid, the taxed gain when everything is sold at the end. */
class General {
  ledger = new Ledger();
  tax = 0;
  /** Financial income of each year so far. */
  income: number[] = [];

  year(r: number, share: number): void {
    const d = this.ledger.grow(r, share);
    const paid = sum(d);
    const withheld = withLocal(RULES.dividend);
    this.ledger.reinvest({ domestic: d.domestic * (1 - withheld), foreign: d.foreign * (1 - withheld), bond: d.bond * (1 - withheld) });
    this.tax += paid * withheld;
    this.income.push(paid);
  }

  /** Sells everything at the end of the last year: what is left after every tax. */
  sell(otherBase: number): { final: number; comprehensiveYears: number } {
    const gain = this.ledger.taxedGain();
    this.tax += gain * withLocal(RULES.dividend);
    const last = this.income.length - 1;
    if (last >= 0) this.income[last] = (this.income[last] ?? 0) + gain;
    let comprehensiveYears = 0;
    let extra = 0;
    for (const f of this.income) {
      extra += comprehensiveExtra(f, otherBase);
      if (f > RULES.comprehensive) comprehensiveYears += 1;
    }
    this.tax += extra;
    return { final: this.ledger.total() - gain * withLocal(RULES.dividend) - extra, comprehensiveYears };
  }
}

export interface AccountResult {
  /** What the saving is worth after every tax, with the pension credits received (not reinvested). */
  final: number;
  contributed: number;
  /** Every tax paid: withheld on distributions, at the sale or termination or withdrawal, the comprehensive extra. */
  tax: number;
  /** Pension tax credits received (with the local tax). */
  credit: number;
  /** Savings over the account's limits, kept in a general account instead. */
  overflow: number;
  /** Years whose general-account financial income passed 2,000만 원 (종합과세). */
  comprehensiveYears: number;
}

export interface IsaResult extends AccountResult {
  /** An ISA closed before its three years: the relief is paid back. */
  early: boolean;
  /** Accounts opened over the period. */
  accounts: number;
  /** The last ISA moved to the pension account (isaToPension): the extra credit, and the pension tax on the credited part at receipt. */
  transfer: { amount: number; credit: number; laterTax: number } | null;
}

export interface PensionResult extends AccountResult {
  /** The pension was taxed at the separate 16.5% because a year's taxed payout passed 1,500만 원. */
  separate: boolean;
}

export interface Comparison {
  general: AccountResult;
  isa: IsaResult;
  /** Null for an income that cannot open the 서민형 ISA. */
  isaCommoner: IsaResult | null;
  /** Received as a pension from 55; null under five years, when it cannot be. */
  pensionAnnuity: PensionResult | null;
  /** Closed at the end of the period (연금외수령). */
  pensionCancel: PensionResult;
}

/** The last year of each ISA: every `cycle` years, the remainder joining the last one. */
export function isaEnds(years: number, cycle: number): number[] {
  if (cycle <= 0 || years < cycle) return [years];
  const n = Math.floor(years / cycle);
  return Array.from({ length: n }, (_, i) => (i === n - 1 ? years : (i + 1) * cycle));
}

function runGeneral(inp: TaxInputs, w: ByClass, profile: IncomeProfile): AccountResult {
  const g = new General();
  const yearly = inp.monthly * 12;
  for (let y = 1; y <= inp.years; y++) {
    g.ledger.deposit(yearly, w);
    g.year(inp.annualReturn, inp.distributionShare);
  }
  const { final, comprehensiveYears } = g.sell(profile.taxBase);
  return { final, contributed: yearly * inp.years, tax: g.tax, credit: 0, overflow: 0, comprehensiveYears };
}

/** The pension credit of one year's payment (with the local tax) and the part of it credited. */
function pensionCredit(paid: number, base: number, profile: IncomeProfile): { credit: number; credited: number } {
  const income = Math.min(Math.min(paid, base) * profile.creditRate, profile.decidedTax);
  return { credit: income * (1 + RULES.local), credited: income / profile.creditRate };
}

function runIsa(inp: TaxInputs, w: ByClass, profile: IncomeProfile, exempt: number): IsaResult {
  const rules = RULES.isa;
  const yearly = inp.monthly * 12;
  const ends = isaEnds(inp.years, inp.isaCycle);
  const general = new General();
  let isa = new Ledger();
  let distributed = 0;
  let room = 0;
  let paidIn = 0;
  let opened = 1;
  let lump = 0;
  let tax = 0;
  let overflow = 0;
  let early = false;
  let last = 0;
  let lastYears = 0;
  for (let y = 1; y <= inp.years; y++) {
    if (y === opened) {
      isa = new Ledger();
      distributed = 0;
      room = 0;
      paidIn = 0;
    }
    // Unused room carries over, within the account's total.
    room = Math.min(room + rules.annual, rules.total - paidIn);
    for (const amount of [lump, yearly]) {
      const put = Math.min(amount, room);
      isa.deposit(put, w);
      room -= put;
      paidIn += put;
      general.ledger.deposit(amount - put, w);
      overflow += amount - put;
    }
    lump = 0;
    const d = isa.grow(inp.annualReturn, inp.distributionShare);
    isa.reinvest(d);
    distributed += sum(d);
    general.year(inp.annualReturn, inp.distributionShare);
    if (!ends.includes(y)) continue;
    // Termination: the account's interest and dividends net of its losses; a KRX equity fund's gain is
    // not income but its loss is netted.
    const held = y - opened + 1;
    const net = Math.max(0, distributed + Math.min(0, isa.value.domestic - isa.basis.domestic) +
      GAIN_TAXED.reduce((s, c) => s + isa.value[c] - isa.basis[c], 0));
    const t = held < rules.minYears ? net * withLocal(RULES.dividend) : Math.max(0, net - exempt) * withLocal(rules.rate);
    early ||= held < rules.minYears;
    tax += t;
    const after = isa.total() - t;
    if (y < inp.years) {
      lump = after;
      opened = y + 1;
    } else {
      last = after;
      lastYears = held;
    }
  }
  const g = general.sell(profile.taxBase);
  let transfer: IsaResult['transfer'] = null;
  if (inp.isaToPension && lastYears >= rules.minYears) {
    const p = RULES.pension;
    const base = p.creditBase + Math.min(last * p.transferShare, p.transferCap);
    const { credit, credited } = pensionCredit(last, base, profile);
    transfer = { amount: last, credit, laterTax: credited * withLocal(p.annuity[inp.annuityAge]) };
  }
  return {
    final: last + g.final + (transfer === null ? 0 : transfer.credit - transfer.laterTax),
    contributed: yearly * inp.years,
    tax: tax + general.tax + (transfer?.laterTax ?? 0),
    credit: transfer?.credit ?? 0,
    overflow,
    comprehensiveYears: g.comprehensiveYears,
    early,
    accounts: ends.length,
    transfer,
  };
}

function runPension(inp: TaxInputs, w: ByClass, profile: IncomeProfile, annuity: boolean): PensionResult {
  const p = RULES.pension;
  const yearly = inp.monthly * 12;
  const ledger = new Ledger();
  const general = new General();
  let paidIn = 0;
  let credited = 0;
  let credit = 0;
  let overflow = 0;
  for (let y = 1; y <= inp.years; y++) {
    const put = Math.min(yearly, p.annual);
    ledger.deposit(put, w);
    general.ledger.deposit(yearly - put, w);
    overflow += yearly - put;
    paidIn += put;
    const c = pensionCredit(put, p.creditBase, profile);
    credit += c.credit;
    credited += c.credited;
    ledger.reinvest(ledger.grow(inp.annualReturn, inp.distributionShare));
    general.year(inp.annualReturn, inp.distributionShare);
  }
  // What was paid in without a credit comes out untaxed; the credited payments and every gain are taxed.
  const taxed = Math.max(0, ledger.total() - (paidIn - credited));
  const separate = annuity && taxed / p.payoutYears > p.separateLimit;
  const rate = !annuity || separate ? p.other : p.annuity[inp.annuityAge];
  const t = taxed * withLocal(rate);
  const g = general.sell(profile.taxBase);
  return {
    final: ledger.total() - t + credit + g.final,
    contributed: yearly * inp.years,
    tax: t + general.tax,
    credit,
    overflow,
    comprehensiveYears: g.comprehensiveYears,
    separate,
  };
}

/** Every account for the inputs; null when the weights add up to nothing. */
export function compareAccounts(inp: TaxInputs): Comparison | null {
  const w = normalizedWeights(inp.weights);
  if (w === null) return null;
  const profile = incomeProfile(inp.wage);
  return {
    general: runGeneral(inp, w, profile),
    isa: runIsa(inp, w, profile, RULES.isa.exempt),
    isaCommoner: profile.commoner ? runIsa(inp, w, profile, RULES.isa.exemptCommoner) : null,
    pensionAnnuity: inp.years >= RULES.pension.minYears ? runPension(inp, w, profile, true) : null,
    pensionCancel: runPension(inp, w, profile, false),
  };
}

/** The comparison had the period ended after each year: one per year from the first. */
export function compareByYear(inp: TaxInputs): Comparison[] {
  const out: Comparison[] = [];
  for (let years = 1; years <= inp.years; years++) {
    const c = compareAccounts({ ...inp, years });
    if (c !== null) out.push(c);
  }
  return out;
}

// ---- the paper account's mix ----

export interface PaperPart {
  symbol: string;
  /** Null for a dollar holding, which the comparison leaves out (a US stock's gain is a capital gain). */
  cls: AssetClass | null;
  /** Won at the latest quote, or at cost without one. */
  value: number;
  /** A won holding the server does not name a fund: a KRX stock, taxed like a KRX equity fund. */
  single: boolean;
}

export interface PaperMix {
  /** Percentages by class over the won holdings, one decimal; null without any. */
  weights: ByClass | null;
  parts: PaperPart[];
}

const FUND_CLASS: Readonly<Record<string, AssetClass>> = {
  domestic_equity: 'domestic', foreign_equity: 'foreign', bond: 'bond', commodity: 'bond',
};

/** The paper account's holdings (every sleeve) by class, for the comparison's weights. Cash is left out. */
export function paperMix(status: TradingStatus): PaperMix {
  const bySymbol = new Map<string, PaperPart>();
  for (const sleeve of status.sleeves) {
    for (const h of sleeve.holdings) {
      const value = h.value ?? h.cost;
      const known = bySymbol.get(h.symbol);
      if (known !== undefined) {
        known.value += value;
        continue;
      }
      const cls = h.currency === 'USD' ? null : FUND_CLASS[h.fund] ?? 'domestic';
      bySymbol.set(h.symbol, { symbol: h.symbol, cls, value, single: h.currency === 'KRW' && FUND_CLASS[h.fund] === undefined });
    }
  }
  const parts = [...bySymbol.values()].sort((a, b) => b.value - a.value);
  const totals = zeros();
  for (const p of parts) if (p.cls !== null) totals[p.cls] += p.value;
  const total = sum(totals);
  const pct = (v: number) => Math.round(v / total * 1000) / 10;
  return {
    weights: total > 0 ? { domestic: pct(totals.domestic), foreign: pct(totals.foreign), bond: pct(totals.bond) } : null,
    parts,
  };
}
