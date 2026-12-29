// The screens of the auto-trading record (TradingScreen.tsx, docs/trading.md 8 '화면 API'): how an
// equity curve did, the owner's yardstick against the S&P 500 ETF, each sleeve's weight, and the order
// log read as a timeline. Pure functions; the words are the screens'.
import { formatFixed, formatKrw, formatSigned, formatUsd, MISSING } from '../lib/format.ts';
import type {
  TradingAuditEntry,
  TradingBarVerdict,
  TradingBookPlan,
  TradingBooksPoint,
  TradingComparison,
  TradingCurvePoint,
  TradingDecision,
  TradingIntent,
  TradingPremium,
  TradingRiskCheck,
  TradingStatus,
} from '../lib/model.ts';

export const STRATEGY_LABEL: Record<string, string> = {
  accumulate: '정기 적립', park: '현금·초단기채', dual_momentum: '듀얼 모멘텀', earnings_drift: '실적 드리프트',
  stocks: '종목 판단', '': '현금 보관',
};

/**
 * What each strategy does, by strategy name, for the owner's quick look (the strategy tab's ? button):
 * what it buys, what it judges by, when it buys and sells, what stops it and its weight in the default
 * mix. The one place these words live; they follow docs/trading.md 9, which is the reference.
 */
export interface StrategyHelp {
  buys: string;
  basis: string;
  timing: string;
  guards: string;
  weight: string;
}

/** The checks every sleeve's orders pass (docs/trading.md 5, 6), after each strategy's own. */
export const COMMON_GUARDS = '모든 묶음 공통: 긴급 정지, 데이터 이상·시장 조치의 매수 보류, 묶음·계좌 위험 한도 검사를 통과해야 주문한다.';

export const STRATEGY_HELP: Record<string, StrategyHelp> = {
  accumulate: {
    buys: '360750 TIGER 미국S&P500(기본) 한 종목.',
    basis: '시세를 보지 않고 날짜만 본다.',
    timing: '묶음 자금을 12번에 나눠 매달 1일(서울)에 한 번분까지 원가로 산다. 놓친 회차는 다음 기회에 함께 사고, 팔지 않는다.',
    guards: '정해진 회차보다 더 사지 않는다.',
    weight: '기본 조합 55%(5,000,000원 중 2,750,000원), 묶음 안 종목 비중 상한 1.',
  },
  park: {
    buys: '153130 KODEX 단기채권(원화 초단기채 ETF, 기본).',
    basis: '묶음 자금(비중 몫 + 다른 묶음이 정수 주로 사지 못한 잔액).',
    timing: '자금까지 원가로 사고, 원가가 자금보다 평균 원가로 한 주 이상 많아지면 그만큼 판다.',
    guards: '한 주 미만의 차이로는 사고팔지 않는다.',
    weight: '기본 조합 15%(750,000원) + 잔액, 묶음 안 종목 비중 상한 1.',
  },
  dual_momentum: {
    buys: '069500 KODEX 200, 379800 KODEX 미국S&P500 중 1개, 아니면 현금 ETF 153130.',
    basis: '월말(지난달 KRX 마지막 거래일) 수정 종가의 12개월 총수익. 가장 높은 후보가 현금 ETF보다 높아야 그 후보를 든다.',
    timing: '달마다 한 번 신호가 바뀐다. 고르지 않은 후보는 팔고 고른 것을 칸 금액까지 산다.',
    guards: '12개월 이력이 없는 후보는 순위에서 빠지고, 종가가 없으면 쉰다. 신용 스프레드 축소·이동평균 전환은 옵션(기본 꺼짐).',
    weight: '기본 조합 15%(750,000원), 묶음 안 종목 비중 상한 1.',
  },
  earnings_drift: {
    buys: '소유자가 정한 미국 개별 종목 후보(STOCKS_TRADING_DRIFT_SYMBOLS). 기본은 후보가 없어 쉰다.',
    basis: '발표 EPS가 발표 전에 저장해 둔 평균 추정치를 웃돌았는지.',
    timing: '발표 뒤 첫 두 거래일 안에 사서 NYSE 20거래일 들고 판다. 다음 분기가 추정치를 밑돌거나 후보에서 빠져도 판다.',
    guards: '발표 뒤에 기록된 추정치는 쓰지 않는다. 늦게 본 신호는 쫓아 사지 않는다.',
    weight: '기본 조합 5%(250,000원), 종목 하나에 묶음 자금의 20%까지.',
  },
  stocks: {
    buys: '매주 규칙이 수집 종목에서 고른 개별 주식(1주 가격이 종목 몫 이하, 20일 평균 거래대금 100억 원 이상, 등급 +1 이상, 상위 10개)과 소유자가 직접 포함한 종목.',
    basis: '월말 전에 저장된 모멘텀 등급(최근 1개월을 뺀 12개월 수익률의 순위), 같으면 점수가 높은 순으로 위 5개.',
    timing: '달마다 순위를 다시 매긴다. 고른 종목은 종목 몫까지 사고, 순위에서 밀리거나 후보에서 빠진 보유는 판다. 가격이 올라도 줄여 팔지 않는다.',
    guards: '악재 공시 뒤 30일, 실적 발표 전 7일·뒤 3일, 공시를 읽지 못할 때, 거래 정지·매수 유의면 새로 사지 않는다. 외부 평가자의 보류는 그 주 후보에서 빼기만 한다.',
    weight: '기본 조합 10%(500,000원), 종목 하나에 묶음 자금의 1/5(종목 비중 상한 0.25).',
  },
};

/** The strategy of a sleeve in words; an unknown name as written. */
export function strategyLabel(name: string): string {
  return STRATEGY_LABEL[name] ?? name;
}

/** A price in its currency: 21,450원, $41.20. */
export function priceText(value: number, currency: 'KRW' | 'USD'): string {
  return currency === 'USD' ? formatUsd(value) : formatKrw(value);
}

/** A fraction as a percentage with one decimal: 0.1234 → 12.3%. */
export function percentText(fraction: number): string {
  return `${formatFixed(fraction * 100, 1)}%`;
}

export const DECISION_LABEL: Record<TradingDecision, string> = { adopt: 'B 채택', keep: '유지', early: '판단 이르다' };

/** The owner's bar in words: "연수익↑·샤프↑, 최대 낙폭 +5%p 이내". */
export function barText(drawdownRise: number): string {
  return `연수익↑·샤프↑, 최대 낙폭 +${Number((drawdownRise * 100).toPrecision(3))}%p 이내`;
}

/**
 * The bar's figures in points and what they say: "연수익 +1.20%p · 샤프 +0.15 · 최대 낙폭 +2.10%p(허용 +5%p) → 통과".
 * Over too few days (`enough` false) a year's return is a few days' stretched to a year, so neither it nor
 * the verdict that rests on it is written.
 */
export function verdictText(v: TradingBarVerdict, enough: boolean): string {
  const points = (fraction: number) => `${formatSigned(fraction * 100, 2)}%p`;
  const rest = `샤프 ${formatSigned(v.sharpeGain, 2)} · 최대 낙폭 ${points(v.drawdownRise)}(허용 +${
    Number((v.drawdownLimit * 100).toPrecision(3))}%p)`;
  return enough ? `연수익 ${points(v.returnGain)} · ${rest} → ${v.pass ? '통과' : '미통과'}` : rest;
}

/**
 * What paper book B does, one sentence a rule in the owner's words, from its plan: each sleeve, what it
 * does with what it earns and when it stops. `nameOf` names a symbol.
 */
export function bookRules(plan: TradingBookPlan, nameOf: (symbol: string) => string): string[] {
  const share = (weight: number) => `${Number((weight * 100).toPrecision(3))}%`;
  const rules = plan.sleeves.map((s) => {
    const names = s.symbols.map(nameOf).join(', ');
    switch (s.strategy) {
      case 'accumulate':
        return `${names} ${share(s.weight)}: ${s.installments === 1 ? '첫날부터 다 사서 계속 듭니다.' : `${s.installments}달에 나눠 사서 계속 듭니다.`}`;
      case 'park':
        return `${names} ${share(s.weight)}: 현금 대신 듭니다.`;
      case 'dual_momentum': {
        const rest = {
          cash: `${nameOf(s.cash)}보다 못 벌었으면`,
          ma: `최근 ${s.maMonths}개월 평균보다 낮으면`,
          both: `${nameOf(s.cash)}보다 못 벌었거나 최근 ${s.maMonths}개월 평균보다 낮으면`,
          '': '조건에 들지 않으면',
        }[s.filter];
        return `모멘텀 ${share(s.weight)}: ${names} 가운데 지난 12개월에 가장 많이 오른 ${s.top}개를 듭니다. ${rest} 그 자리는 ${
          nameOf(s.cash)}로 쉽니다. 달마다 한 번 다시 고릅니다.`;
      }
      default:
        return `${strategyLabel(s.strategy)} ${share(s.weight)}.`;
    }
  });
  if (plan.compound) {
    rules.push(
      `번 돈과 분배금은 다시 투자하고, 매년 첫 거래일에 ${plan.sleeves.map((s) => Number((s.weight * 100).toPrecision(3))).join('/')} 비중으로 다시 맞춥니다.`,
      `계좌가 가장 높았던 때보다 ${share(plan.drawdown)} 떨어지면 주문을 모두 멈추고, 소유자가 재개해야 다시 움직입니다. 하루에 ${
        share(plan.dailyLoss)} 넘게 떨어진 날은 사지 않고 다음 거래일에 이어서 삽니다.`,
    );
  }
  return rules;
}

/**
 * The owner's bar on the paper books' comparison, as the screens write it: what it says of book B
 * ('' for a weekly review made under the earlier bar, which has no decision of this one), what book B
 * gained against book A in percent points and Sharpe ratio and whether that passes, and the warning of
 * a sample too short to judge (null with enough days).
 */
export function comparisonVerdict(c: Pick<TradingComparison, 'days' | 'minDays' | 'enough' | 'verdict'> & {
  decision: TradingDecision | '';
}): { decision: string; line: string; pass: boolean; warning: string | null } {
  if (c.decision === '') return { decision: '판정 없음', line: '이전 기준으로 만든 회고라 지금 기준의 판정이 없습니다.', pass: false, warning: null };
  return {
    decision: DECISION_LABEL[c.decision],
    line: verdictText(c.verdict, c.enough),
    pass: c.verdict.pass,
    warning: c.enough ? null : `표본 부족: 거래일 ${c.days}일 / 최소 ${c.minDays}일. 지금 수치는 참고만 하고 판정으로 쓰지 않습니다.`,
  };
}

/** "12. 21. 14:03" in Seoul. */
export function seoulTime(at: string): string {
  const d = new Date(at);
  const date = d.toLocaleDateString('ko-KR', { timeZone: 'Asia/Seoul', month: 'numeric', day: 'numeric' });
  const time = d.toLocaleTimeString('ko-KR', { timeZone: 'Asia/Seoul', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
  return `${date} ${time}`;
}

// ---- curves ----

export interface CurveStats {
  /** The last point's equity over the capital, less 1; null while the curve has only its start. */
  returnRate: number | null;
  /** The deepest fall from a running peak (the capital at first), as a positive fraction. */
  maxDrawdown: number;
  /**
   * The yearly Sharpe ratio of the day-end returns from the start (the mean over the standard
   * deviation, × √252, no risk-free return); null before two days' ends or without a spread.
   */
  sharpe: number | null;
}

export function curveStats(points: readonly TradingCurvePoint[], capital: number): CurveStats {
  let peak = capital;
  let maxDrawdown = 0;
  for (const p of points) {
    peak = Math.max(peak, p.equity);
    if (peak > 0) maxDrawdown = Math.max(maxDrawdown, (peak - p.equity) / peak);
  }
  const returns: number[] = [];
  let prev = capital;
  for (const p of points) {
    if (p.kind !== 'close') continue;
    if (prev > 0) returns.push(p.equity / prev - 1);
    prev = p.equity;
  }
  let sharpe: number | null = null;
  if (returns.length >= 2) {
    const mean = returns.reduce((s, r) => s + r, 0) / returns.length;
    const sd = Math.sqrt(returns.reduce((s, r) => s + (r - mean) ** 2, 0) / (returns.length - 1));
    if (sd > 0) sharpe = mean / sd * Math.sqrt(252);
  }
  const last = points.at(-1);
  return { returnRate: points.length < 2 || last === undefined || capital <= 0 ? null : last.equity / capital - 1, maxDrawdown, sharpe };
}

/** One book on the books' chart: its return at each point and its running peak's, as fractions; below its peak the book is under water. */
export interface BookLine {
  values: number[];
  peaks: number[];
}

/**
 * The paper books' chart (docs/trading.md 14 '비교와 판정'): each book's return from its equity just
 * before the first compared day, a first point where both are 0, then each compared day's close. `held`
 * is the benchmark's return at the same points, null when a day lacks it.
 */
export function booksLines(curve: readonly TradingBooksPoint[]): { labels: string[]; a: BookLine; b: BookLine; held: number[] | null } {
  const line = (equity: (p: TradingBooksPoint) => number): BookLine => {
    const values = [0, ...curve.map((p) => equity(p) - 1)];
    let peak = 0;
    return { values, peaks: values.map((v) => (peak = Math.max(peak, v))) };
  };
  const held = curve.flatMap((p) => (p.held === null ? [] : [p.held - 1]));
  return { labels: ['시작', ...curve.map((p) => p.date.slice(5))], a: line((p) => p.a), b: line((p) => p.b),
    held: held.length === curve.length && held.length > 0 ? [0, ...held] : null };
}

/**
 * The owner's bar (docs/trading.md 11 '해석할 때') on the account against the benchmark: a higher
 * return, a higher Sharpe ratio, and a maximum drawdown at most `limit` deeper. `returnGap`,
 * `drawdownRise` and `limit` are percentage points (the account's less the benchmark's), `sharpeGap` the
 * Sharpe ratios' difference. `meets` is null until both curves have the two days' ends a Sharpe ratio needs.
 */
export interface Yardstick {
  returnGap: number;
  sharpeGap: number | null;
  drawdownRise: number;
  limit: number;
  meets: boolean | null;
}

/** `drawdownRise` is the bar's (TradingBar), a fraction. */
export function yardstick(account: CurveStats, benchmark: CurveStats, drawdownRise: number): Yardstick {
  const rise = (account.maxDrawdown - benchmark.maxDrawdown) * 100;
  const limit = drawdownRise * 100;
  if (account.returnRate === null || benchmark.returnRate === null || account.sharpe === null || benchmark.sharpe === null) {
    return { returnGap: 0, sharpeGap: null, drawdownRise: rise, limit, meets: null };
  }
  const returnGap = (account.returnRate - benchmark.returnRate) * 100;
  const sharpeGap = account.sharpe - benchmark.sharpe;
  return { returnGap, sharpeGap, drawdownRise: rise, limit, meets: returnGap > 0 && sharpeGap > 0 && rise <= limit + 1e-9 };
}

// ---- weights ----

export interface SleeveWeight {
  id: string;
  strategy: string;
  /** The configured share of the capital; null for a sleeve no longer configured. */
  target: number | null;
  /** The sleeve's holdings at market over the account's equity; null while a holding has no quote. */
  actual: number | null;
}

/** The account's equity: its capital, realized profit and the holdings' unrealized profit. */
export function accountEquity(status: TradingStatus): number | null {
  const { capital, realized, unrealized } = status.account;
  return capital === null || unrealized === null ? null : capital + realized + unrealized;
}

/**
 * The account's total return: the realized profit (the distributions booked included) and the
 * holdings' unrealized profit, in won and over the capital; null while a holding has no quote, the
 * rate also without a capital.
 */
export function totalReturn(status: TradingStatus): { won: number; rate: number | null } | null {
  const { capital, realized, unrealized } = status.account;
  if (unrealized === null) return null;
  const won = realized + unrealized;
  return { won, rate: capital === null || capital <= 0 ? null : won / capital };
}

/** One symbol the account holds, summed over the sleeves that hold it. Won but the quantity. */
export interface HeldSymbol {
  symbol: string;
  quantity: number;
  cost: number;
  /** Null while a sleeve's holding of it has no quote. */
  value: number | null;
  unrealized: number | null;
}

/** The account's holdings by symbol, the largest market value (then cost) first. */
export function heldSymbols(status: TradingStatus): HeldSymbol[] {
  const out = new Map<string, HeldSymbol>();
  for (const s of status.sleeves) {
    for (const h of s.holdings) {
      const got = out.get(h.symbol);
      if (got === undefined) {
        out.set(h.symbol, { symbol: h.symbol, quantity: h.quantity, cost: h.cost, value: h.value, unrealized: h.unrealized });
        continue;
      }
      got.quantity += h.quantity;
      got.cost += h.cost;
      got.value = got.value === null || h.value === null ? null : got.value + h.value;
      got.unrealized = got.unrealized === null || h.unrealized === null ? null : got.unrealized + h.unrealized;
    }
  }
  return [...out.values()].sort((a, b) => (b.value ?? b.cost) - (a.value ?? a.cost));
}

export function sleeveWeights(status: TradingStatus): SleeveWeight[] {
  const equity = accountEquity(status);
  return status.sleeves.map((s) => ({
    id: s.id,
    strategy: s.strategy,
    target: s.weight,
    actual: equity === null || equity <= 0 || s.value === null ? null : s.value / equity,
  }));
}

// ---- the order log ----

/** How an intent ended, as the log filters it. */
export type Outcome = 'hand' | 'filled' | 'open' | 'canceled' | 'risk' | 'book' | 'broker' | 'unknown';

export const OUTCOME_LABEL: Record<Outcome, string> = {
  hand: '앱에서 직접 판매', filled: '체결', open: '진행 중', canceled: '취소', risk: '거절(위험 검사)', book: '건너뜀(호가)', broker: '거절(증권사)',
  unknown: '결과 모름',
};

export function intentOutcome(intent: TradingIntent): Outcome {
  if (intent.risk?.hand !== undefined) return 'hand';
  switch (intent.state) {
    case 'filled':
      return 'filled';
    case 'submitting':
    case 'accepted':
    case 'partially_filled':
      return 'open';
    case 'canceled':
      return 'canceled';
    case 'rejected':
      if (intent.riskPassed) return 'broker';
      return intent.risk?.book?.outcome === 'reject' ? 'book' : 'risk';
    default:
      return 'unknown';
  }
}

/**
 * A trading day's orders (intents that passed the risk check) and fills (intents with a share filled), without the
 * sales the owner made in the app.
 */
export function dayCounts(all: readonly TradingIntent[]): { orders: number; fills: number } {
  const intents = all.filter((i) => i.risk?.hand === undefined);
  return {
    orders: intents.filter((i) => i.riskPassed).length,
    fills: intents.filter((i) => i.filledQuantity > 0).length,
  };
}

export interface LogFilter {
  /** '' for every one. */
  sleeve: string;
  symbol: string;
  outcome: Outcome | '';
}

export function filterIntents(intents: readonly TradingIntent[], f: LogFilter): TradingIntent[] {
  return intents.filter((i) => (f.sleeve === '' || i.sleeve === f.sleeve) && (f.symbol === '' || i.symbol === f.symbol) &&
    (f.outcome === '' || intentOutcome(i) === f.outcome));
}

const CHECK_LABEL: Record<string, string> = {
  order: '주문 형식', halt: '정지 상태', universe: '대상 종목', suspended: '거래 정지', buy_warning: '매수 유의', session: '주문 창',
  market_orders: '시장가', price_band: '가격 범위', quote_age: '시세 나이', book_age: '호가 나이', order_amount: '주문 1건 금액', daily_orders: '일 주문 수',
  cooldown: '재주문 쿨다운', capital: '운용 자금', daily_loss: '일 손실', drawdown: '기간 손실', position_weight: '종목 비중',
  spread_bp: '스프레드', depth_ratio: '잔량 대비 수량',
};

export function checkLabel(check: string): string {
  return CHECK_LABEL[check] ?? check;
}

const EVIDENCE_LABEL: Record<string, string> = {
  installment: '적립 회차', months: '총 회차', goal_krw: '목표 원가', budget_krw: '예산', cost_krw: '원가', price_krw: '가격',
  capital_krw: '묶음 자금', cash_return: '현금 12개월', candidates: '후보 수', picks: '고른 수', month_end: '월말', rank: '순위',
  grade: '등급', score: '점수', session: '보유 거래일', estimate: '추정 EPS', eps: '발표 EPS', surprise: '서프라이즈',
};

/** One value of a signal's evidence in words: "적립 회차 1", "목표 원가 229,166원", "069500 12개월 +12.4%". */
export function evidenceText(key: string, value: number): string {
  const signed = `${formatSigned(value * 100, 1)}%`;
  if (key.startsWith('return_')) return `${key.slice('return_'.length)} 12개월 ${signed}`;
  const label = EVIDENCE_LABEL[key] ?? key;
  if (key.endsWith('_krw')) return `${label} ${formatKrw(value)}`;
  if (key === 'cash_return' || key === 'surprise') return `${label} ${signed}`;
  if (key === 'month_end') {
    const v = Math.round(value);
    return `${label} ${Math.floor(v / 10000)}-${String(Math.floor(v / 100) % 100).padStart(2, '0')}-${String(v % 100).padStart(2, '0')}`;
  }
  return `${label} ${Number.isInteger(value) ? value : formatFixed(value, 2)}`;
}

/** The checks that measure against no limit, in words when they fail. */
const REFUSED: Record<string, string> = {
  order: '주문 형식이나 시세가 올바르지 않아 거절', universe: '거래 대상 종목이 아니라 거절', suspended: '거래 정지 종목이라 거절',
  buy_warning: '매수 유의 종목이라 거절', session: '주문 창 밖이라 거절',
};

/** A failed check in words, or its value against its limit: "가격 범위 3.1% > 2.0%". */
export function checkText(c: TradingRiskCheck): string {
  // The halt check's value is the state's level: 1 reducing, 2 halted.
  if (c.check === 'halt') return c.value === 1 ? '계좌가 신규 매수 정지 중이라 거절' : '계좌가 정지 중이라 거절';
  const refused = REFUSED[c.check];
  if (refused !== undefined) return refused;
  const ratio = c.check === 'price_band' || c.check === 'daily_loss' || c.check === 'drawdown' || c.check === 'position_weight';
  const money = c.check === 'order_amount' || c.check === 'capital';
  const seconds = c.check === 'quote_age' || c.check === 'book_age';
  const shown = (v: number) => (seconds ? `${formatFixed(v, 1)}초` : ratio ? percentText(v) : money ? formatKrw(v) : c.check === 'spread_bp' ? `${formatFixed(v, 1)}bp` :
    Number.isInteger(v) ? String(v) : formatFixed(v, 2));
  if (c.limit === null) return `${checkLabel(c.check)}: 한도가 설정 안 됨`;
  return `${checkLabel(c.check)} ${shown(c.value)} ${c.ok ? '≤' : '>'} ${shown(c.limit)}`;
}

/**
 * An ETF premium as the screens show it: the signed percentage ('—' without a read), what it was read
 * against with its alert limit, and whether an intraday premium is beyond that limit. Shown only.
 */
export function premiumText(p: TradingPremium | null | undefined): { text: string; note: string; over: boolean } {
  if (p === null || p === undefined) return { text: MISSING, note: '', over: false };
  if (p.state !== 'ok' || p.premium === undefined) return { text: MISSING, note: 'NAV를 읽지 못함', over: false };
  const over = p.navKind === 'inav' && p.limit > 0 && Math.abs(p.premium) > p.limit;
  const note = `${p.navKind === 'inav' ? 'iNAV' : '최근 NAV'} 기준${p.limit > 0 ? ` · 경고 ±${p.limit}%` : ''}`;
  return { text: `${formatSigned(p.premium, 2)}%`, note, over };
}

/** The failed checks of the sleeve and the account in lines: one both fail alike is named once. */
function failedLines(sleeve: readonly TradingRiskCheck[], account: readonly TradingRiskCheck[]): string[] {
  const own = sleeve.filter((c) => !c.ok).map(checkText);
  const whole = account.filter((c) => !c.ok).map(checkText);
  return [
    ...own.map((text) => (whole.includes(text) ? text : `묶음 ${text}`)),
    ...whole.filter((text) => !own.includes(text)).map((text) => `계좌 ${text}`),
  ];
}

/** One step of an intent's timeline. */
export interface Step {
  kind: 'decide' | 'risk' | 'book' | 'premium' | 'order';
  /** RFC 3339; null when the ledger has no time of its own for the step. */
  at: string | null;
  title: string;
  lines: string[];
  tone: 'ok' | 'fail' | 'wait' | 'plain';
}

const EVENT_LABEL: Record<string, string> = {
  sent: '보냄', accepted: '접수', partially_filled: '부분 체결', filled: '체결', rejected: '증권사 거절', canceled: '취소',
  unknown: '결과 모름', stuck: '확정 못 함(정지)', reconciled: '대사',
};

/**
 * The intent's way from the strategy's decision through the sleeve's and the account's risk checks
 * and the quote book read before sending (a held buy, a skipped one) to the broker's events.
 */
export function timeline(intent: TradingIntent): Step[] {
  const steps: Step[] = [];
  const price = (v: number) => priceText(v, intent.currency);
  const s = intent.signal;
  if (s !== undefined) {
    const target = s.targetKind === 'weight' ? `목표 비중 ${percentText(s.target)}` : `목표 ${formatFixed(s.target, 0)}주`;
    steps.push({ kind: 'decide', at: s.createdAt, title: `판단 · ${strategyLabel(s.strategy)}`, tone: 'plain',
      lines: [target, ...Object.entries(s.evidence ?? {}).map(([k, v]) => evidenceText(k, v))] });
  }
  const risk = intent.risk;
  if (risk?.hand !== undefined) {
    steps.push({ kind: 'decide', at: null, title: '증권사 앱에서 직접 판매', tone: 'plain',
      lines: [`봇이 낸 주문이 아님 · 앱의 매도 ${risk.hand.filled}주 중 이 묶음 몫 ${intent.quantity}주`] });
  } else if (risk !== null) {
    const passed = risk.sleeve.outcome === 'pass' && risk.account.outcome === 'pass';
    steps.push({
      kind: 'risk', at: null, title: passed ? '위험 검사 통과' : '위험 검사 거절', tone: passed ? 'ok' : 'fail',
      lines: passed
        ? [`묶음 ${risk.sleeve.checks.length}개 · 계좌 ${risk.account.checks.length}개 검사`]
        : failedLines(risk.sleeve.checks, risk.account.checks),
    });
    const b = risk.book;
    if (b !== undefined) {
      const lines: string[] = [];
      if (b.state === 'ok' && b.bid !== undefined && b.ask !== undefined) {
        lines.push(`매수호가 ${price(b.bid)} · 매도호가 ${price(b.ask)}`);
        lines.push(`스프레드 ${formatFixed(b.spreadBp ?? 0, 1)}bp${b.ticks !== undefined ? ` (${formatFixed(b.ticks, 0)}틱)` : ''}` +
          `${b.depthRatio !== undefined ? ` · 잔량 대비 ${percentText(b.depthRatio)}` : ''}`);
      } else {
        lines.push({ none: '호가를 읽지 못함', invalid: '쓸 수 없는 호가', stale: '오래된 호가', ok: '' }[b.state]);
      }
      for (const c of b.checks ?? []) if (!c.ok) lines.push(checkText(c));
      if (b.held !== undefined) {
        lines.unshift(`${seoulTime(b.held.since)}부터 ${b.held.checks}번 미룸 (그때 스프레드 ${formatFixed(b.held.spreadBp, 1)}bp)`);
      }
      const skipped = b.outcome === 'reject';
      steps.push({
        kind: 'book', at: b.at ?? null, lines,
        title: skipped ? '호가 넓음 · 그날 건너뜀' : b.held !== undefined ? '호가 보류 뒤 보냄' : intent.side === 'buy' ? '호가 확인' : '호가 기록',
        tone: skipped ? 'fail' : b.held !== undefined ? 'wait' : 'ok',
      });
    }
    const p = risk.premium;
    if (p !== undefined) {
      const shown = premiumText(p);
      const lines = p.state === 'ok' && p.price !== undefined && p.nav !== undefined
        ? [`시장가 ${price(p.price)} · ${p.navKind === 'inav' ? 'iNAV' : 'NAV'} ${formatFixed(p.nav, 2)}원`,
          `괴리율 ${shown.text}${p.trackingError === undefined ? '' : ` · 추적오차 ${formatFixed(p.trackingError, 2)}%`} · ${shown.note}`]
        : [shown.note];
      steps.push({ kind: 'premium', at: p.at ?? null, title: shown.over ? '괴리율 기록 · 경고 기준 넘음' : '괴리율 기록', lines,
        tone: shown.over ? 'wait' : 'plain' });
    }
  }
  for (const e of intent.events ?? []) {
    const lines: string[] = [];
    if (e.filledQuantity !== null && e.avgPrice !== null) lines.push(`누적 ${formatFixed(e.filledQuantity, 0)}주 · 평균 ${price(e.avgPrice)}`);
    if (e.errorCode !== null) lines.push(`오류 코드 ${e.errorCode}`);
    const bad = e.kind === 'rejected' || e.kind === 'unknown' || e.kind === 'stuck';
    steps.push({ kind: 'order', at: e.at, title: EVENT_LABEL[e.kind] ?? e.kind, lines,
      tone: bad ? 'fail' : e.kind === 'filled' ? 'ok' : 'plain' });
  }
  return steps;
}

const AUDIT_LABEL: Record<TradingAuditEntry['action'], string> = {
  mode: '모드', limit: '한도', halt: '정지', reduce: '신규 매수 정지', resume: '재개', release: '결과 모르는 주문 풀기',
};
const HALT_WORD: Record<string, string> = { active: '정상', reducing: '신규 매수 정지', halted: '정지' };
const MODE_WORD: Record<string, string> = { off: '꺼짐', paper: '페이퍼', mock: '모의', live: '실주문' };

/** An audit row in words: its action, and what it changed when the detail says. */
export function auditText(e: TradingAuditEntry): { title: string; change: string; reason: string } {
  const d = (typeof e.detail === 'object' && e.detail !== null ? e.detail : {}) as Record<string, unknown>;
  const from = d.from as Record<string, unknown> | number | undefined;
  const to = d.to as Record<string, unknown> | number | undefined;
  let change = '';
  if (e.action === 'limit') {
    change = `${d.sleeve ? `${String(d.sleeve)} ` : ''}${String(d.key ?? '')} ${from ?? '없음'} → ${to ?? ''}`.trim();
  } else if (typeof from === 'object' && typeof to === 'object') {
    const word = e.action === 'mode' ? (s: Record<string, unknown>) => `${MODE_WORD[String(s.mode)] ?? s.mode} · ${HALT_WORD[String(s.halt)] ?? s.halt}`
      : (s: Record<string, unknown>) => HALT_WORD[String(s.halt)] ?? String(s.halt);
    change = `${word(from)} → ${word(to)}`;
  }
  if (e.action === 'release' && d.notSplit === true) {
    const currency = d.currency === 'USD' ? 'USD' : 'KRW';
    const links = Array.isArray(d.evidence) ? d.evidence.filter((x) => typeof x === 'string') : [];
    return { title: '분할 아님으로 풀기(봇)', change: `${String(d.symbol)} ${priceText(Number(d.known), currency)} → ${priceText(Number(d.price), currency)}`,
      reason: [typeof d.reason === 'string' ? d.reason : '', ...links].filter((x) => x !== '').join(' · ') };
  }
  if (e.action === 'release' && d.handSale === true) {
    const parts = (Array.isArray(d.sleeves) ? d.sleeves : []) as { sleeve: string; quantity: number }[];
    return { title: '앱에서 판 주식 적기', reason: typeof d.reason === 'string' ? d.reason : '',
      change: `${String(d.symbol)} ${parts.map((p) => `${p.sleeve} −${p.quantity}주`).join(' · ')} @ ${
        priceText(Number(d.avgPrice), d.currency === 'USD' ? 'USD' : 'KRW')}` };
  }
  if (e.action === 'release') {
    const filled = Number(d.filled);
    const outcome = filled > 0
      ? `${formatFixed(filled, 0)}주 체결 @ ${priceText(Number(d.avgPrice), d.currency === 'USD' ? 'USD' : 'KRW')}` : '체결 없음';
    const own = Array.isArray(d.ownOrders) ? d.ownOrders.length : 0;
    change = `${String(d.symbol)} ${d.side === 'sell' ? '매도' : '매수'} ${formatFixed(Number(d.quantity), 0)}주 → ${outcome}${
      own > 0 ? ` (직접 낸 주문 ${own}건 제외)` : ''}`;
    return { title: AUDIT_LABEL.release, change, reason: typeof d.reason === 'string' ? d.reason : '' };
  }
  const reason = typeof to === 'object' && typeof to.reason === 'string' ? to.reason : '';
  return { title: AUDIT_LABEL[e.action] ?? e.action, change, reason };
}

/** The span of trading days a log reads: the `days` up to today, inclusive. */
export function logSpan(today: string, days: number): { from: string; to: string } {
  const d = new Date(`${today}T00:00:00Z`);
  d.setUTCDate(d.getUTCDate() - (days - 1));
  return { from: d.toISOString().slice(0, 10), to: today };
}
