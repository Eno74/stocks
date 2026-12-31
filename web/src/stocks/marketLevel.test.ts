import { afterEach, describe, expect, it, vi } from 'vitest';
import { getMarketLevels } from './api.ts';
import { levelBasis, levelRate, levelShare, soldVerdict } from './marketLevel.ts';
import type { LevelPast, MarketLevel } from './model.ts';

// Made-up figures.
const past: LevelPast = {
  from: '1990-03', through: '2026-12-17', dividends: true,
  same: { months: 31, periods: 7, mean: 0.041, up: 0.645 }, all: { months: 400, periods: 34, mean: 0.052, up: 0.7 },
  sold: { yearly: 0.0311, drawdown: -0.31 }, held: { yearly: 0.0449, drawdown: -0.4 },
};
const level: MarketLevel = {
  code: 'SPX', date: '2026-12-18', state: 'hot', gap: 0.123, yearReturn: -0.01, days: 200, pastStatus: 'ok', past,
};

afterEach(() => vi.unstubAllGlobals());

describe('market level', () => {
  it('writes rates and shares', () => {
    expect(levelRate(0.1234)).toBe('+12.3%');
    expect(levelRate(null)).toBe('—');
    expect(levelShare(0.645)).toBe('65%');
  });

  it('says what selling did against holding, as the table rounds it', () => {
    // 3.1% and 4.5% are shown: 1.4 points, whatever lies behind the rounding.
    expect(soldVerdict('hot', past)).toBe(
      "과거에 '과열'일 때마다 팔고 현금으로 있었으면, 계속 든 것보다 연수익은 1.4%p 낮았고 최대 낙폭은 9.0%p 작았습니다.");
    expect(soldVerdict('below', { ...past, sold: { yearly: 0.06, drawdown: -0.45 } })).toBe(
      "과거에 '추세 꺾임'일 때마다 팔고 현금으로 있었으면, 계속 든 것보다 연수익은 1.5%p 높았고 최대 낙폭은 5.0%p 컸습니다.");
    expect(soldVerdict('hot', { ...past, sold: past.held })).toBe(
      "과거에 '과열'일 때마다 팔고 현금으로 있었으면, 계속 든 것과 연수익도 최대 낙폭도 같았습니다.");
    expect(soldVerdict('hot', { ...past, sold: { yearly: null, drawdown: null } })).toBeNull();
  });

  it('names the basis of each index and a history it could not refresh', () => {
    expect(levelBasis(level, past)).toBe(
      '1990년 3월부터 월말마다 · 배당 포함 지수(상태는 배당 제외 지수로 판정) · 비용·세금·현금 이자는 넣지 않음 · 야후 2026-12-17 종가까지');
    expect(levelBasis({ ...level, pastStatus: 'failed' }, { ...past, dividends: false })).toMatch(/배당 제외 지수 .*마지막 저장본으로 계산$/);
  });

  it('takes the answer of the server and refuses another shape', async () => {
    const answer = (body: unknown) => vi.stubGlobal('fetch', vi.fn(async () => Response.json(body)));
    const empty = { code: 'KOSPI', date: null, state: null, gap: null, yearReturn: null, days: 0, pastStatus: 'pending', past: null };
    answer({ averageDays: 200, overheat: 0.1, indices: [level, empty] });
    expect((await getMarketLevels()).indices).toEqual([level, empty]);
    answer({ averageDays: 200, overheat: 0.1, indices: [{ ...level, state: 'cheap' }] });
    await expect(getMarketLevels()).rejects.toThrow();
  });
});
