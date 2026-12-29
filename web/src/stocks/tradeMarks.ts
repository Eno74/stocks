// The paper books' fills on the stock chart (StockChart.tsx, docs/trading.md 8 '화면 API'): the bar each
// falls in, one mark per bar, side and book, and why each fill happened in words: the sleeve, the rule
// that made the order, the values it judged by and what held the order back or cut it. Pure functions.
import { formatFixed, formatKrw, formatSigned, formatUsd } from '../lib/format.ts';
import type { TradingBookId, TradingFill } from '../lib/model.ts';
import { barIndexOf } from './disclosures.ts';
import { gradeText } from './grades.ts';
import { priceText, strategyLabel } from './tradingReport.ts';

export const BOOK_NAME: Record<TradingBookId, string> = { A: '장부 A', B: '장부 B' };

export const SIDE_NAME = { buy: '매수', sell: '매도' } as const;

/** The triangles of a buy (▲) and a sell (▼) in a 16px box. */
export const TRADE_PATH = { buy: 'M8 3.5 13.5 12.5h-11z', sell: 'M8 12.5 13.5 3.5h-11z' } as const;

/** The fills of one bar, side and book, oldest first. */
export interface TradeMark {
  side: 'buy' | 'sell';
  book: TradingBookId;
  fills: TradingFill[];
}

/**
 * The marks of each bar by its index in `dates` (oldest first; a fill falls in the last bar starting on
 * or before its date): buys before sells and book A before B, so a bar's marks stack in a fixed order.
 * Fills before the first bar are left out.
 */
export function tradeMarks(dates: readonly string[], fills: readonly TradingFill[]): Map<number, TradeMark[]> {
  const out = new Map<number, TradeMark[]>();
  for (const fill of fills) {
    const index = barIndexOf(dates, fill.date);
    if (index < 0) continue;
    const list = out.get(index) ?? [];
    const side = fill.intent.side;
    const mark = list.find((m) => m.side === side && m.book === fill.book);
    if (mark === undefined) list.push({ side, book: fill.book, fills: [fill] });
    else mark.fills.push(fill);
    out.set(index, list);
  }
  for (const list of out.values()) {
    list.sort((a, b) => (a.side === b.side ? 0 : a.side === 'buy' ? -1 : 1) || a.book.localeCompare(b.book));
    for (const mark of list) mark.fills.sort((a, b) => a.at.localeCompare(b.at));
  }
  return out;
}

/** Why a fill happened, in words. */
export interface FillReason {
  /** The sleeve's strategy: 정기 적립, 듀얼 모멘텀, 종목 판단, 실적 드리프트, 현금·초단기채. */
  sleeve: string;
  /** The rule that made the order, one line. */
  rule: string;
  /** The values it judged by. */
  facts: string[];
  /** What held the order back or cut it. */
  blocked: string[];
}

const VETO_NAME: Record<string, string> = {
  offering: '유상증자', audit: '감사의견', trading_halt: '거래정지 공시', designation: '관리종목·투자경고', earnings: '실적 발표 전후',
  'filings unread': '공시를 읽지 못함', halted: '거래 정지·매수 유의',
};

/** The strategies' reasons to hold still (Decision.Rest) that carry no number, in words. */
const REST_TEXT: Record<string, string> = {
  'no quote': '시세가 없는 종목이 있음',
  'no candidates': '후보 없음',
  'no candidates picked yet': '아직 고른 후보 없음',
  "no candidate's grade reaches the floor": '등급 하한을 넘는 후보 없음',
  'no candidate has a fresh earnings report': '최근 실적이 저장된 후보 없음',
  'no high-yield spread read before the month end: new buys are not cut': '월말 전 하이일드 스프레드가 없어 신규 매수를 줄이지 않음',
  "the high-yield spread is under stress: the picks' new buys are cut and the rest holds the cash symbol":
    '하이일드 스프레드 위험: 고른 종목의 신규 매수를 줄이고 나머지는 현금 ETF로',
  "the best candidate's return is not above cash: every slot holds the cash symbol": '최상위 후보도 현금 ETF보다 못해 모든 칸을 현금 ETF로',
  'the best candidate is not above its moving average: every slot holds the cash symbol': '최상위 후보가 이동평균 아래라 모든 칸을 현금 ETF로',
  'the best candidate is not above both cash and its moving average: every slot holds the cash symbol':
    '최상위 후보가 현금 ETF와 이동평균을 함께 넘지 못해 모든 칸을 현금 ETF로',
};

/** One part of a strategy's reason to hold still in words; an unknown one as written. */
function restText(rest: string): string {
  const known = REST_TEXT[rest];
  if (known !== undefined) return known;
  let m = /^(\d+) of (\d+) picks wait on a veto \((.+)\)$/.exec(rest);
  if (m !== null) {
    const why = (m[3] ?? '').split(', ').map((part) => {
      const n = /^(.+) (\d+)$/.exec(part);
      return n === null ? part : `${VETO_NAME[n[1] ?? ''] ?? n[1]} ${n[2]}`;
    });
    return `고른 ${m[2]}종목 중 ${m[1]}종목은 거부권으로 진입 보류(${why.join(', ')})`;
  }
  m = /^(\d+) holdings without a grade or filings are held$/.exec(rest);
  if (m !== null) return `등급·공시가 없는 보유 ${m[1]}종목은 그대로 둠`;
  m = /^(\d+) of (\d+) candidates lack a fresh earnings report$/.exec(rest);
  if (m !== null) return `후보 ${m[2]}개 중 ${m[1]}개는 최근 실적이 없음`;
  m = /^(\d+) of (\d+) candidates' latest reports have no estimate stored before the release$/.exec(rest);
  if (m !== null) return `후보 ${m[2]}개 중 ${m[1]}개는 발표 전에 저장한 추정치가 없음`;
  return rest;
}

/** 20261130 as 2026-11-30. */
function dateOf(value: number): string {
  const v = Math.round(value);
  return `${Math.floor(v / 10000)}-${String(Math.floor(v / 100) % 100).padStart(2, '0')}-${String(v % 100).padStart(2, '0')}`;
}

const signedPercent = (fraction: number) => `${formatSigned(fraction * 100, 1)}%`;

/** The rule and the values of a fill's signal, by its strategy. */
function ruleOf(fill: TradingFill): { rule: string; facts: string[] } {
  const signal = fill.intent.signal;
  if (fill.intent.risk?.hand !== undefined) return { rule: '증권사 앱에서 직접 판매(봇의 주문 아님)', facts: [] };
  if (signal === undefined) return { rule: '판단 기록 없음', facts: [] };
  const ev = signal.evidence ?? {};
  const buy = fill.intent.side === 'buy';
  const symbol = fill.intent.symbol;
  // A sell with no values is a holding the configuration no longer names (sellOthers).
  if (!buy && Object.keys(ev).length === 0) return { rule: '설정 후보에서 빠진 종목 정리', facts: [] };
  switch (signal.strategy) {
    case 'accumulate': {
      const { installment: k, months, goal_krw: goal } = ev;
      return {
        rule: k !== undefined && months !== undefined ? `정기 적립 ${k}/${months}회차분 매수` : '정기 적립 회차분 매수',
        facts: goal === undefined ? [] : [`목표 원가 ${formatKrw(goal)}까지`],
      };
    }
    case 'park': {
      const { capital_krw: capital, budget_krw: budget, cost_krw: cost } = ev;
      if (buy) return { rule: '현금 묶음을 자금까지 채움', facts: capital === undefined ? [] : [`묶음 자금 ${formatKrw(capital)}(다른 묶음의 잔액 포함)`] };
      return {
        rule: '원가가 묶음 몫보다 많아 줄임',
        facts: budget === undefined || cost === undefined ? [] : [`원가 ${formatKrw(cost)} > 몫 ${formatKrw(budget)}`],
      };
    }
    case 'dual_momentum': {
      const cash = ev.cash_return;
      const field = Object.entries(ev)
        .filter(([k]) => k.startsWith('return_'))
        .map(([k, r]) => ({ symbol: k.slice('return_'.length), r }))
        .sort((a, b) => b.r - a.r);
      const facts = field.length === 0 ? [] : [
        `12개월 ${field.map((f) => `${f.symbol} ${signedPercent(f.r)}`).join(' · ')}${cash === undefined ? '' : ` · 현금 ${signedPercent(cash)}`}`,
      ];
      const gap = ev[`ma_gap_${symbol}`];
      if (gap !== undefined) facts.push(`월말 종가가 이동평균 대비 ${signedPercent(gap)}`);
      const rank = field.findIndex((f) => f.symbol === symbol);
      const own = field[rank];
      if (own !== undefined) {
        if (buy) return { rule: `12개월 수익률 ${rank + 1}위로 고른 종목`, facts };
        return {
          rule: cash !== undefined && own.r <= cash ? '12개월 수익률이 현금 ETF 이하라 정리' : `순위 ${rank + 1}위로 밀려 고른 종목에서 빠짐`,
          facts,
        };
      }
      // The cash ETF: it holds the slots no pick takes, and is trimmed when picks come back.
      const picks = ev.picks;
      if (buy) {
        return { rule: `고른 종목이 없는 칸을 현금 ETF로 채움${picks === undefined ? '' : `(고른 종목 ${picks}개)`}`, facts };
      }
      return { rule: '고른 종목을 사려고 현금 ETF를 줄임', facts };
    }
    case 'earnings_drift': {
      const { session, surprise, eps, estimate } = ev;
      if (!buy) {
        return { rule: session === undefined ? '드리프트 보유 조건이 끝나 정리' : `발표 뒤 ${session}거래일: 드리프트 보유 조건이 끝나 정리`, facts: [] };
      }
      const facts = eps !== undefined && estimate !== undefined ? [`발표 EPS ${formatUsd(eps)} > 추정 ${formatUsd(estimate)}`] : [];
      return {
        rule: `실적 서프라이즈${surprise === undefined ? '' : ` ${signedPercent(surprise)}`}${
          session === undefined ? '' : `, 발표 뒤 ${session + 1}번째 거래일에 진입`}`,
        facts,
      };
    }
    case 'stocks': {
      const { month_end: end, rank, grade, score, picks, budget_krw: budget } = ev;
      const graded = [
        grade === undefined ? null : `등급 ${gradeText(grade)}`,
        score === undefined ? null : `점수 ${formatFixed(score, 2)}`,
      ].filter((s) => s !== null).join(', ');
      const facts = end === undefined ? [] : [`월말 ${dateOf(end)} 등급 순위${graded === '' ? '' : `(${graded})`}`];
      if (!buy) return { rule: `등급 순위 ${rank ?? '?'}위로 고른 종목에서 빠짐`, facts };
      if (budget !== undefined) facts.push(`종목 몫 ${formatKrw(budget)}까지`);
      return { rule: `등급 순위 ${rank ?? '?'}위${picks === undefined ? '' : `, 고른 ${picks}종목 중 하나`}`, facts };
    }
    default:
      return { rule: `목표 ${formatFixed(signal.target, 0)}주`, facts: [] };
  }
}

/** Why fill happened: its sleeve, its rule, what it judged by and what held it back or cut it. */
export function fillReason(fill: TradingFill): FillReason {
  const intent = fill.intent;
  const signal = intent.signal;
  const { rule, facts } = ruleOf(fill);
  const blocked: string[] = [];
  const note = signal?.note ?? null;
  if (note !== null) {
    if (note.want !== note.held) facts.push(`보유 ${formatFixed(note.held, 0)}주 → 목표 ${formatFixed(note.want, 0)}주`);
    if (note.multiplier !== undefined && note.shares < note.want) {
      const by = note.source === 'ewma' ? 'EWMA 변동성 축소' : `보정(${note.source ?? ''})`;
      blocked.push(`${by} ×${formatFixed(note.multiplier, 2)}: 목표 ${formatFixed(note.want, 0)}주 → ${formatFixed(note.shares, 0)}주`);
    }
    if (note.reprice !== undefined && note.first !== undefined) {
      blocked.push(`앞 주문 ${note.reprice}건이 체결되지 않아 지정가를 다시 매겨 냄(처음 ${priceText(note.first, intent.currency)})`);
    }
    const step = Math.abs(note.shares - note.held);
    if (note.order < step) blocked.push(`주문 1건 한도로 ${formatFixed(step, 0)}주 중 ${formatFixed(note.order, 0)}주만 주문(나머지는 다음 주문)`);
    if (intent.quantity < note.order) {
      blocked.push(`위험 검사가 ${formatFixed(note.order, 0)}주를 ${formatFixed(intent.quantity, 0)}주로 줄임`);
    }
    for (const part of (note.rest ?? '').split('; ')) if (part !== '') blocked.push(restText(part));
  }
  const held = intent.risk?.book?.held;
  if (held !== undefined) blocked.push(`호가가 넓어 ${held.checks}번 기다린 뒤 주문`);
  if (fill.quantity < intent.quantity) {
    blocked.push(`${formatFixed(intent.quantity, 0)}주 중 ${formatFixed(fill.quantity, 0)}주만 체결${intent.state === 'canceled' ? '(나머지 취소)' : ''}`);
  }
  if (fill.review !== null) {
    if (fill.review.verdict === 'pass') facts.push(`평가자 통과: ${fill.review.reason}`);
    else blocked.push(`평가자 보류: ${fill.review.reason}`);
  }
  return { sleeve: strategyLabel(signal?.strategy ?? intent.sleeve), rule, facts, blocked };
}

/** A fill in one line: "매수 12주 · 21,100원" (the average price in the order's currency). */
export function fillText(fill: TradingFill): string {
  return `${SIDE_NAME[fill.intent.side]} ${formatFixed(fill.quantity, 0)}주 · ${priceText(fill.price, fill.intent.currency)}`;
}
