// Text of the weekly review tab (WeeklyReview.tsx): the server's numbers as the page writes them.
import { formatChangeRate, formatFixed, formatKrw, formatPointChange, formatUsd, MISSING } from '../lib/format.ts';
import type { WeeklyAIStatus, WeeklyCount, WeeklySchedule, WeeklyScheduleItem, WeeklyTrading } from './model.ts';

/** "12/14–12/20" of two YYYY-MM-DD dates. */
export function weekRange(from: string, to: string): string {
  const short = (date: string) => `${Number(date.slice(5, 7))}/${Number(date.slice(8, 10))}`;
  return `${short(from)}–${short(to)}`;
}

/** A fraction as a signed percent with two decimals: +0.42%, −1.14%; null is "—". */
export function weeklyRate(value: number | null): string {
  return formatChangeRate(value === null ? null : value * 100);
}

/** A fraction as an unsigned percent, one decimal unless asked for two: 51.2%, 0.32%; null is "—". */
export function weeklyShare(value: number | null, digits: 1 | 2 = 1): string {
  return value === null ? MISSING : `${formatFixed(value * 100, digits)}%`;
}

/** The account's week less the S&P 500 held as it is, in percent points ("계좌 −0.3%p"); "" without both. */
export function benchmarkGap(trading: WeeklyTrading): string {
  const { account, benchmark } = trading;
  return account.return === null || benchmark === null ? '' : `계좌 ${formatPointChange((account.return - benchmark) * 100)}`;
}

/** "체결 3 · 취소 1", or "없음". */
export function countsText(counts: readonly WeeklyCount[]): string {
  return counts.length === 0 ? '없음' : counts.map((c) => `${c.reason} ${c.count}`).join(' · ');
}

/** A price in its currency: 46,000원 or $123.45. */
export function weeklyPrice(value: number, currency: 'KRW' | 'USD'): string {
  return currency === 'KRW' ? formatKrw(value) : formatUsd(value);
}

/** What became of a review's AI sentences, by its AI status; shown when it has none. */
export const AI_STATUS_TEXT: Readonly<Record<WeeklyAIStatus, string>> = {
  ok: 'DeepSeek이 쓴 해석입니다.',
  off: '서버에 DeepSeek 키가 없어 AI 해석을 쓰지 않았습니다.',
  over_budget: '이번 달 AI 예산을 다 써서 숫자만 보냈습니다.',
  failed: 'DeepSeek 호출이 실패해 숫자만 보냈습니다.',
  rejected: 'AI 답이 숫자를 직접 쓰거나 형식이 맞지 않아 버렸습니다.',
  pending: 'AI 해석을 기다리는 중이었습니다.',
};

export type WeeklyItemKind = '휴장' | '지표' | '실적' | '만기' | '지수' | 'ETF';

export interface WeeklyItem extends WeeklyScheduleItem {
  kind: WeeklyItemKind;
}

const KIND_ORDER: readonly WeeklyItemKind[] = ['휴장', '지표', '실적', '만기', '지수', 'ETF'];

/**
 * Next week's items by date, then closures, indicators, earnings, expiries, index reviews and the
 * auto-trading ETFs' distribution ex-dates on the same date.
 */
export function scheduleItems(schedule: WeeklySchedule): WeeklyItem[] {
  const items: WeeklyItem[] = [
    ...schedule.closures.map((e) => ({ ...e, kind: '휴장' as const })),
    ...schedule.indicators.map((e) => ({ ...e, kind: '지표' as const })),
    ...schedule.earnings.map((e) => ({ ...e, kind: '실적' as const })),
    ...schedule.expiries.map((e) => ({ ...e, kind: '만기' as const })),
    ...schedule.rebalances.map((e) => ({ ...e, kind: '지수' as const })),
    ...schedule.distributions.map((e) => ({ ...e, kind: 'ETF' as const })),
  ];
  return items.sort((a, b) => a.date.localeCompare(b.date) || KIND_ORDER.indexOf(a.kind) - KIND_ORDER.indexOf(b.kind));
}

const WEEKDAYS = ['일', '월', '화', '수', '목', '금', '토'];

/** "12/22(화)" of a YYYY-MM-DD date. */
export function weekdayDate(date: string): string {
  const day = new Date(`${date}T00:00:00Z`).getUTCDay();
  return `${Number(date.slice(5, 7))}/${Number(date.slice(8, 10))}(${WEEKDAYS[day]})`;
}
