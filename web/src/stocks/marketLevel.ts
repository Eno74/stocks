import { formatFixed, formatSigned, MISSING } from '../lib/format.ts';
import type { LevelPast, MarketLevel, MarketLevelState } from './model.ts';

export const LEVEL_NAME: Readonly<Record<MarketLevel['code'], string>> = { SPX: 'S&P 500', KOSPI: '코스피' };

export const LEVEL_TEXT: Readonly<Record<MarketLevelState, string>> = { hot: '과열', normal: '보통', below: '추세 꺾임' };

/** A fraction as a signed percentage with one decimal: +12.3%; null is "—". */
export function levelRate(rate: number | null): string {
  return rate === null ? MISSING : `${formatSigned(rate * 100, 1)}%`;
}

/** "68%"; null is "—". */
export function levelShare(share: number | null): string {
  return share === null ? MISSING : `${formatFixed(share * 100, 0)}%`;
}

/** The difference of two rates as they are shown, in tenths of a point, so the sentence agrees with the table. */
function points(a: number, b: number): number {
  return Math.round(a * 1000) - Math.round(b * 1000);
}

/**
 * What leaving the index in that state did in the past, against holding it: "과거에 '과열'일 때마다 팔고
 * 현금으로 있었으면, 계속 든 것보다 연수익은 1.2%p 낮았고 최대 낙폭은 3.0%p 작았습니다."; null without both.
 */
export function soldVerdict(state: MarketLevelState, past: LevelPast): string | null {
  const { sold, held } = past;
  if (sold.yearly === null || held.yearly === null || sold.drawdown === null || held.drawdown === null) return null;
  const gain = points(sold.yearly, held.yearly);
  // Drawdowns are negative: the higher one is the smaller fall.
  const relief = points(sold.drawdown, held.drawdown);
  const what = `과거에 '${LEVEL_TEXT[state]}'일 때마다 팔고 현금으로 있었으면, 계속 든 것`;
  if (gain === 0 && relief === 0) return `${what}과 연수익도 최대 낙폭도 같았습니다.`;
  const amount = (tenths: number) => `${formatFixed(Math.abs(tenths) / 10, 1)}%p`;
  const yearly = gain === 0 ? '연수익은 같았고' : `연수익은 ${amount(gain)} ${gain < 0 ? '낮았고' : '높았고'}`;
  const fall = relief === 0 ? '최대 낙폭은 같았습니다' : `최대 낙폭은 ${amount(relief)} ${relief > 0 ? '작았습니다' : '컸습니다'}`;
  return `${what}보다 ${yearly} ${fall}.`;
}

/** What the past figures are made of: since when, dividends, and what is left out. */
export function levelBasis(level: MarketLevel, past: LevelPast): string {
  const dividends = !past.dividends
    ? '배당 제외 지수'
    : '배당 포함 지수(상태는 배당 제외 지수로 판정)';
  const stale = level.pastStatus === 'failed' ? ' · 새로 받지 못해 마지막 저장본으로 계산' : '';
  return `${past.from.slice(0, 4)}년 ${Number(past.from.slice(5, 7))}월부터 월말마다 · ${dividends} · 비용·세금·현금 이자는 넣지 않음 · 야후 ${past.through} 종가까지${stale}`;
}
