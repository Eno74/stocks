// Status of the account's own rules (GET /api/stocks/rules) over its manual holdings, priced holdings
// and stock events. Computed here and shown only on the stocks page; nothing is sent and no order is placed.
import { daysUntil } from './marketSchedule.ts';
import type { Portfolio, StockEvent, StockRule, StockRuleKind } from '../lib/model.ts';
import { formatPrice, formatRate, holdingRows } from '../lib/stocks.ts';

/** 'unknown': a price, the exchange rate or the events needed for the check are missing. */
export type RuleStatus = 'ok' | 'near' | 'active' | 'unknown';

export const RULE_STATUS_LABEL: Readonly<Record<RuleStatus, string>> = {
  ok: '정상',
  near: '근접',
  active: '적용 중',
  unknown: '확인 불가',
};

export const RULE_KIND_LABEL: Readonly<Record<StockRuleKind, string>> = {
  stopLoss: '손절선',
  weightCap: '비중 한도',
  earningsBlackout: '실적 전 매수 금지',
  cashFloor: '최소 현금 비중',
};

/** A line rule is 근접 once this share of the way to its line (−8% for a −10% stop-loss, 16% for a 20% cap). */
export const NEAR_RATIO = 0.8;
/** An earnings blackout is 근접 this many days before it starts. */
export const BLACKOUT_NEAR_DAYS = 7;

/** Most important first: what the summary of several checks shows. */
const STATUS_ORDER: readonly RuleStatus[] = ['active', 'near', 'unknown', 'ok'];

export interface RuleCheck {
  rule: StockRule;
  /** The symbol checked; null for cashFloor. */
  symbol: string | null;
  status: RuleStatus;
  /** What was measured, e.g. "−8.20% · 선 −10%". */
  detail: string;
}

export interface RuleInputs {
  /** Null before the first portfolio answer. */
  portfolio: Portfolio | null;
  /** Null before the first events answer. */
  events: readonly StockEvent[] | null;
  /** Watchlist symbols; with the holdings they are what an every-symbol earnings rule covers. */
  watchlist: readonly string[];
  /** Seoul date, YYYY-MM-DD. */
  today: string;
}

function percent(value: number): string {
  return `${Number(value.toFixed(1))}%`;
}

/** Worst status first by STATUS_ORDER; no checks is ok. */
export function worstStatus(statuses: Iterable<RuleStatus>): RuleStatus {
  let worst: RuleStatus = 'ok';
  for (const s of statuses) if (STATUS_ORDER.indexOf(s) < STATUS_ORDER.indexOf(worst)) worst = s;
  return worst;
}

/** "손절선 −10%", "비중 한도 20%", "실적 5일 전 매수 금지", "현금 10% 이상". */
export function ruleLine(rule: Pick<StockRule, 'kind' | 'value'>): string {
  switch (rule.kind) {
    case 'stopLoss': return `손절선 −${percent(rule.value)}`;
    case 'weightCap': return `비중 한도 ${percent(rule.value)}`;
    case 'earningsBlackout': return `실적 ${rule.value}일 전 매수 금지`;
    case 'cashFloor': return `현금 ${percent(rule.value)} 이상`;
  }
}

/** Status of a line the measured value approaches from the safe side: `toward` grows toward the line. */
function lineStatus(toward: number, line: number): RuleStatus {
  if (toward >= line) return 'active';
  return toward >= line * NEAR_RATIO ? 'near' : 'ok';
}

/**
 * One check per rule and covered symbol (one per cashFloor rule). An every-symbol rule covers the held
 * symbols (and, for earningsBlackout, the watchlist) that have no rule of the same kind of their own.
 * Weights are of priced holdings in won, like the holdings table; the cash weight adds the cashFloor cash.
 */
export function checkRules(rules: readonly StockRule[], inputs: RuleInputs): RuleCheck[] {
  const { portfolio, events, watchlist, today } = inputs;
  const rows = portfolio === null ? [] : holdingRows(portfolio).filter((row) => row.quantity > 0);
  const rowOf = new Map(rows.map((row) => [row.symbol, row] as const));
  const cash = rules.find((r) => r.kind === 'cashFloor')?.cash ?? 0;
  const priced = rows.every((row) => row.valueKrw !== null);
  const held = rows.reduce((sum, row) => sum + (row.valueKrw ?? 0), 0);
  const assets = held + cash;

  const targets = (rule: StockRule): string[] => {
    if (rule.symbol !== null) return [rule.symbol];
    const mine = new Set(rules.filter((r) => r.kind === rule.kind && r.symbol !== null).map((r) => r.symbol));
    const pool = rule.kind === 'earningsBlackout' ? [...rows.map((row) => row.symbol), ...watchlist] : rows.map((row) => row.symbol);
    return [...new Set(pool)].filter((s) => !mine.has(s));
  };

  const out: RuleCheck[] = [];
  for (const rule of rules) {
    if (rule.kind === 'cashFloor') {
      let status: RuleStatus = 'unknown';
      let detail = '보유 자료를 아직 가져오지 않았습니다';
      if (portfolio !== null && !priced) detail = '시세나 환율이 없는 종목이 있어 계산할 수 없습니다';
      else if (portfolio !== null && assets <= 0) detail = '보유 종목과 현금이 없습니다';
      else if (portfolio !== null) {
        const weight = cash / assets * 100;
        // The floor is crossed by falling: measure the shortfall against the floor.
        status = weight < rule.value ? 'active' : weight < rule.value / NEAR_RATIO ? 'near' : 'ok';
        detail = `현금 ${percent(weight)} (${formatPrice(cash, 'KRW')})`;
      }
      out.push({ rule, symbol: null, status, detail });
      continue;
    }
    for (const symbol of targets(rule)) {
      const row = rowOf.get(symbol);
      let status: RuleStatus = 'unknown';
      let detail: string;
      if (rule.kind === 'earningsBlackout') {
        if (events === null) {
          detail = '종목 일정을 아직 가져오지 않았습니다';
        } else {
          const next = events
            .filter((e) => e.symbol === symbol && e.kind === 'earnings' && daysUntil(today, e.date) >= 0)
            .sort((a, b) => a.date.localeCompare(b.date))[0];
          if (next === undefined) {
            status = 'ok';
            detail = '알려진 실적 발표 일정 없음';
          } else {
            const days = daysUntil(today, next.date);
            status = days <= rule.value ? 'active' : days <= rule.value + BLACKOUT_NEAR_DAYS ? 'near' : 'ok';
            detail = `실적 ${days === 0 ? 'D-day' : `D-${days}`}${next.estimated ? ' (예상)' : ''}`;
          }
        }
      } else if (portfolio === null) {
        detail = '보유 자료를 아직 가져오지 않았습니다';
      } else if (row === undefined) {
        status = 'ok';
        detail = '보유하지 않음';
      } else if (rule.kind === 'stopLoss') {
        const rate = row.profitLoss === null || row.cost <= 0 ? null : row.profitLoss / row.cost * 100;
        if (rate === null) detail = '시세 없음';
        else {
          status = lineStatus(-rate, rule.value);
          detail = `수익률 ${formatRate(rate)}`;
        }
      } else if (!priced || row.valueKrw === null || held <= 0) {
        detail = '시세나 환율이 없는 종목이 있어 비중을 계산할 수 없습니다';
      } else {
        const weight = row.valueKrw / held * 100;
        status = lineStatus(weight, rule.value);
        detail = `비중 ${percent(weight)}`;
      }
      out.push({ rule, symbol, status, detail });
    }
  }
  return out;
}

/** The checks about one symbol, most important first. */
export function checksOf(checks: readonly RuleCheck[], symbol: string): RuleCheck[] {
  return checks
    .filter((c) => c.symbol === symbol)
    .sort((a, b) => STATUS_ORDER.indexOf(a.status) - STATUS_ORDER.indexOf(b.status));
}
