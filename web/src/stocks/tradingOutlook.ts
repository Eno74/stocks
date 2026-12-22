// 다음 주문 and 쉬는 이유 on the home's 자동매매 현황 (TradingHomeCard.tsx): the engine's latest decision
// for each sleeve (the status's outlook, internal/trading/outlook.go) in words. A strategy's reason to
// rest comes as the engine logs it (Decision.Rest, English, parts joined by '; '); REST_LABEL turns each
// known part into Korean and keeps an unknown one as written. Pure functions.
import { formatFixed, formatKrw, stockLabel } from '../lib/format.ts';
import type { TradingPendingOrder, TradingSleeveOutlook, TradingStatus } from '../lib/model.ts';
import { HALT_LABEL, reasonLabel } from '../lib/trading.ts';
import { seoulTime, strategyLabel } from './tradingReport.ts';

/** The stocks sleeve's vetoes (internal/trading/stocks.go Stocks.veto) in words. */
const VETO_LABEL: Record<string, string> = {
  halted: '거래 정지·매수 유의', 'filings unread': '공시를 읽지 못함', offering: '유상증자 공시', audit: '감사의견 공시',
  trading_halt: '거래정지 공시', designation: '관리종목·투자경고 공시', earnings: '실적 발표 전후',
};

function vetoes(list: string): string {
  return list.split(', ').map((part) => {
    const m = /^(.*) (\d+)$/.exec(part);
    return m === null ? part : `${VETO_LABEL[m[1] ?? ''] ?? m[1]} ${m[2]}`;
  }).join(', ');
}

/**
 * Each Rest text of internal/trading/strategies.go and stocks.go: a change of one there needs its label
 * here (an unknown text shows as written).
 */
const REST_LABEL: readonly (readonly [RegExp, (m: RegExpExecArray) => string])[] = [
  [/^no quote$/, () => '시세 없음'],
  [/^no candidates$/, () => '후보 없음'],
  [/^no candidates picked yet$/, () => '아직 고른 후보 없음'],
  [/^the calendar has no KRX session in the month before$/, () => '지난달 KRX 거래일을 모름'],
  [/^no candidate has a grade stored before the month end and filings of a company$/, () => '월말 전 등급과 회사 공시가 있는 후보 없음'],
  [/^no candidate's grade reaches the floor$/, () => '기준 등급에 드는 후보 없음'],
  [/^(\d+) of (\d+) picks wait on a veto \((.*)\)$/, (m) => `고른 ${m[2]}종목 중 ${m[1]}종목 거부권 대기(${vetoes(m[3] ?? '')})`],
  [/^(\d+) holdings without a grade or filings are held$/, (m) => `등급·공시 없는 보유 ${m[1]}종목은 그대로 둠`],
  [/^no start month or installment count$/, () => '적립 시작 달·횟수 없음'],
  [/^before the first installment$/, () => '첫 적립일 전'],
  [/^no candidates, cash symbol or number of picks$/, () => '후보·현금 종목·고를 수 설정 없음'],
  [/^no month-end or lookback close of the cash symbol$/, () => '현금 종목의 월말·12개월 전 종가 없음'],
  [/^a candidate is not priced in won and no USD\/KRW history is stored$/, () => '원화가 아닌 후보(환율 이력 없음)'],
  [/^no month-end or lookback close of a candidate$/, () => '후보의 월말·12개월 전 종가 없음'],
  [/^no candidate has a close back to the lookback start$/, () => '12개월 이력이 있는 후보 없음'],
  [/^no month-end close of a pick for its moving average$/, () => '이동평균에 쓸 월말 종가 없음'],
  [/^the best candidate is not above both cash and its moving average: every slot holds the cash symbol$/,
    () => '현금 대기: 1위 후보가 현금 수익과 이동평균을 넘지 못함'],
  [/^the best candidate is not above its moving average: every slot holds the cash symbol$/, () => '현금 대기: 1위 후보가 이동평균 아래'],
  [/^the best candidate's return is not above cash: every slot holds the cash symbol$/,
    () => '현금 대기: 1위 후보의 12개월 수익이 현금보다 낮음'],
  [/^no high-yield spread read before the month end: new buys are not cut$/, () => '하이일드 스프레드 없음(신규 매수 그대로)'],
  [/^the high-yield spread is under stress: the picks' new buys are cut and the rest holds the cash symbol$/,
    () => '신용 스트레스: 신규 매수를 줄이고 나머지는 현금 ETF'],
  [/^no candidate has a fresh earnings report$/, () => '최근 실적 발표가 있는 후보 없음'],
  [/^(\d+) of (\d+) candidates lack a fresh earnings report$/, (m) => `후보 ${m[2]}개 중 ${m[1]}개 최근 실적 발표 없음`],
  [/^(\d+) of (\d+) candidates' latest reports have no estimate stored before the release$/,
    (m) => `후보 ${m[2]}개 중 ${m[1]}개 발표 전 예상치 없음`],
];

/** A strategy's reason to rest in Korean, part by part. */
export function restLabel(rest: string): string {
  return rest.split('; ').map((part) => {
    for (const [re, label] of REST_LABEL) {
      const m = re.exec(part);
      if (m !== null) return label(m);
    }
    return part;
  }).join(' · ');
}

/** "1. 1." in Seoul. */
function seoulDate(at: string): string {
  return new Date(at).toLocaleDateString('ko-KR', { timeZone: 'Asia/Seoul', month: 'numeric', day: 'numeric' });
}

/** Why a pending order waits, and until when when that is known. */
export function waitLabel(p: TradingPendingOrder): string {
  const at = p.at === null ? null : seoulTime(p.at);
  switch (p.skip) {
    case 'window': return at === null ? '장 닫힘' : `장 열리면 ${at}`;
    case 'broker_hours': return '증권사 장 시간 밖';
    case 'halt': return '정지·신규 매수 정지라 보류';
    case 'halted': return '이번 확인 중 정지되어 보류';
    case 'stopped': return '시장 조치로 막힘';
    case 'busy': return '앞 주문 처리 뒤';
    case 'unmeasured': return '손익을 잴 시세가 없어 보류';
    case 'cash': return '달러 예수금이 모자라거나 읽히지 않아 보류';
    case 'rejected': return at === null ? '위험 검사 거절' : `위험 검사 거절 · ${at} 다시`;
  }
  if (p.outcome === 'reject') return at === null ? '위험 검사 거절' : `위험 검사 거절 · ${at} 다시`;
  if (p.outcome === 'wait') return '쿨다운·시세·호가 대기';
  return p.skip;
}

/** "가람(0DTF01) 매수 10주", the symbol alone for an order the check does not hold. */
export function orderText(p: TradingPendingOrder, names: ReadonlyMap<string, string>): string {
  const symbol = stockLabel(p.symbol, names.get(p.symbol));
  if (p.side === '') return symbol;
  return `${symbol} ${p.side === 'buy' ? '매수' : '매도'} ${formatFixed(p.shares, 0)}주`;
}

/** What a sleeve's next scheduled change is called. */
const DUE_LABEL: Record<string, string> = { accumulate: '다음 적립', dual_momentum: '다음 신호', stocks: '다음 순위' };

/**
 * One sleeve's state in a line: its pending orders and why each waits, its strategy's reason to rest,
 * the won whole shares leave unbought (when it buys nothing; the cash sleeve takes it when the book has
 * one, `swept`), and its next scheduled change.
 */
export function sleeveLine(s: TradingSleeveOutlook, names: ReadonlyMap<string, string>, swept = true): string {
  return sleeveParts(s, names, swept).join(' · ');
}

function sleeveParts(s: TradingSleeveOutlook, names: ReadonlyMap<string, string>, swept: boolean): string[] {
  if (s.waits) return ['다른 묶음의 판단을 기다림(시세 없는 묶음이 있음)'];
  const parts = s.orders.map((p) => `${orderText(p, names)} · ${waitLabel(p)}`);
  if (s.rest !== '') parts.push(restLabel(s.rest));
  if (s.leftover > 0 && !s.orders.some((p) => p.side === 'buy')) {
    parts.push(`1주 값에 못 미치는 ${formatKrw(s.leftover)}은 ${swept ? '현금 묶음으로' : '현금으로 둠'}`);
  }
  if (s.due !== null) parts.push(`${DUE_LABEL[s.strategy] ?? '다음 변경'} ${seoulDate(s.due)}`);
  return parts.length === 0 ? ['목표대로 보유'] : parts;
}

export interface SleeveRow {
  id: string;
  label: string;
  line: string;
  /**
   * What book B's line of the same sleeve says that book A's does not (its whole line when it only
   * leaves something out, led by '대기 주문 없음' when that is its orders); null when the two are the
   * same or there is no book B.
   */
  trial: string | null;
}

/** Each sleeve of book A's outlook with its line, and book B's where it differs. */
export function sleeveRows(status: TradingStatus, names: ReadonlyMap<string, string>): SleeveRow[] {
  const a = status.outlook;
  if (a === null) return [];
  const b = status.trialOutlook;
  const [sweptA, sweptB] = [a, b].map((o) => o?.sleeves.some((s) => s.strategy === 'park') ?? false);
  return a.sleeves.map((s) => {
    const parts = sleeveParts(s, names, sweptA ?? false);
    const row = { id: s.id, label: strategyLabel(s.strategy), line: parts.join(' · '), trial: null as string | null };
    if (b === null) return row;
    const other = b.sleeves.find((t) => t.id === s.id);
    if (other === undefined) return { ...row, trial: '묶음 없음' };
    const theirs = sleeveParts(other, names, sweptB ?? false);
    const more = theirs.filter((p) => !parts.includes(p));
    if (more.length > 0) return { ...row, trial: more.join(' · ') };
    if (theirs.length === parts.length) return row;
    return { ...row, trial: [...(other.orders.length === 0 && s.orders.length > 0 ? ['대기 주문 없음'] : []), ...theirs].join(' · ') };
  });
}

/** The pending order that may go first: the earliest known time, then the configuration's order. */
function firstPending(sleeves: readonly TradingSleeveOutlook[]): { sleeve: TradingSleeveOutlook; order: TradingPendingOrder } | null {
  let best: { sleeve: TradingSleeveOutlook; order: TradingPendingOrder } | null = null;
  for (const sleeve of sleeves) {
    for (const order of sleeve.orders) {
      if (best === null || order.at !== null && (best.order.at === null || order.at < best.order.at)) best = { sleeve, order };
    }
  }
  return best;
}

/**
 * The next order of one book in a line: when it may go, what, and which sleeve's. Without a pending
 * order, the earliest scheduled change; a halted book orders nothing.
 */
export function nextLine(status: Pick<TradingStatus, 'halt' | 'changedBy' | 'reason'>, sleeves: readonly TradingSleeveOutlook[],
  names: ReadonlyMap<string, string>): string {
  if (status.halt === 'halted') {
    const why = reasonLabel(status);
    return `없음 · ${HALT_LABEL.halted} 중에는 주문하지 않습니다${why === '' ? '' : `(${why})`}`;
  }
  const first = firstPending(sleeves);
  if (first !== null) {
    return `${orderText(first.order, names)} · ${waitLabel(first.order)} · ${strategyLabel(first.sleeve.strategy)}`;
  }
  const due = sleeves.filter((s) => s.due !== null).sort((x, y) => (x.due ?? '').localeCompare(y.due ?? ''))[0];
  if (due?.due) return `예정된 주문 없음 · ${strategyLabel(due.strategy)} ${DUE_LABEL[due.strategy] ?? '다음 변경'} ${seoulDate(due.due)}`;
  return '예정된 주문 없음';
}

/** Book A's next order and book B's where it differs (null when the same or there is no book B); null before a decision. */
export function nextLines(status: TradingStatus, names: ReadonlyMap<string, string>): { a: string; b: string | null } | null {
  if (status.outlook === null) return null;
  const a = nextLine(status, status.outlook.sleeves, names);
  if (status.trialOutlook === null) return { a, b: null };
  // Book B runs under its own halt state, which the outlook carries as it decided.
  const b = nextLine({ halt: status.trialOutlook.halt, changedBy: '', reason: '' }, status.trialOutlook.sleeves, names);
  return { a, b: b === a ? null : b };
}

/** The symbols the outlooks' orders name, for their names. */
export function outlookSymbols(status: TradingStatus): string[] {
  return [status.outlook, status.trialOutlook].flatMap((o) => o?.sleeves.flatMap((s) => s.orders.map((p) => p.symbol)) ?? []);
}
