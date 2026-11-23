import { describe, expect, it } from 'vitest';
import { directionText, factorDetail, gradeReasons, gradeText, hysteresisText, standingText } from './grades.ts';
import type { GradeFactor, StockGrade } from './model.ts';

function factor(id: GradeFactor['id'], percentile: number | null, metrics: GradeFactor['metrics'] = {}): GradeFactor {
  if (percentile === null) {
    return { id, status: id === 'flow' ? 'no-source' : 'no-data', percentile: null, basis: null, metrics: {} };
  }
  return { id, status: 'ok', percentile, basis: 'peers', metrics };
}

const grade: StockGrade = {
  symbol: '005930',
  date: '2026-11-20',
  grade: 1,
  score: 0.58,
  basis: 'peers',
  rank: 4,
  count: 12,
  nextUp: 0.8,
  fallBelow: 0.55,
  monthAgo: { date: '2026-10-20', grade: -1 },
  direction: 'up',
  factors: [
    factor('momentum', 0.91, { return12m1m: 0.342 }),
    factor('revision', null),
    factor('value', 0.2, { earningsYield: 0.05, eps12m: 3500 }),
    factor('quality', 0.75, { roe: 0.123 }),
    factor('flow', null),
    factor('chart', 0.5, { ma60Gap: 0.081, high52Gap: -0.03 }),
  ],
};

describe('grade reasons', () => {
  it('splits available factors into favorable, unfavorable and middle, and says why the rest are missing', () => {
    const reasons = gradeReasons(grade);
    expect(reasons.plus.map((r) => [r.name, r.detail, r.standing])).toEqual([
      ['모멘텀', '12개월 수익률(최근 1개월 제외) +34.2%', '관심·보유 종목 중 상위 9%'],
      ['퀄리티', 'ROE +12.3%', '관심·보유 종목 중 상위 25%'],
    ]);
    expect(reasons.minus.map((r) => [r.name, r.detail, r.standing])).toEqual([
      ['밸류', '12개월 선행 PER 20.0배', '관심·보유 종목 중 하위 20%'],
    ]);
    expect(reasons.neutral.map((r) => r.detail)).toEqual(['60일선 대비 +8.1%, 52주 고점 대비 −3.0%']);
    expect(reasons.missing).toEqual([
      { factor: 'revision', name: '어닝 리비전', why: '30일 전 컨센서스가 없습니다' },
      { factor: 'flow', name: '수급', why: '수급 수집 전에 매긴 등급입니다' },
    ]);
  });

  it('says US stocks have no flow source, and words the flow inputs', () => {
    const us = gradeReasons({ ...grade, symbol: 'AAPL' });
    expect(us.missing.find((m) => m.factor === 'flow')?.why).toBe('미국 종목은 투자자별 매매 자료가 없습니다');
    expect(factorDetail(factor('flow', 0.8, { netBuy20d: 0.031, netBuy5d: -0.012 })))
      .toBe('외국인·기관 20일 순매수 거래대금의 +3.1%, 5일 −1.2%');
  });

  it('words a value factor on trailing EPS apart from the forward estimate', () => {
    expect(factorDetail(factor('value', 0.5, { earningsYield: 0.1, epsTrailing: 8 }))).toBe('PER 10.0배 (최근 실적)');
    expect(factorDetail(factor('value', 0.5, { earningsYield: -0.02, epsTrailing: -2 }))).toBe('최근 실적 적자');
  });

  it('words the grade, its standing, direction and hysteresis bounds', () => {
    expect([gradeText(3), gradeText(0), gradeText(-2)]).toEqual(['+3', '0', '−2']);
    expect(standingText(0.999, 'history')).toBe('지난 1년 중 상위 1%');
    expect(standingText(0.3, 'history')).toBe('지난 1년 중 하위 30%');
    expect(directionText(grade)).toBe('지난달 −1에서 상승');
    expect(directionText({ ...grade, direction: null, monthAgo: null })).toBe('지난달 기록 없음');
    expect(hysteresisText(grade)).toBe('+2 경계 0.80 · 0.55 미만이면 0');
    expect(hysteresisText({ ...grade, grade: 3, nextUp: null, fallBelow: 0.9 })).toBe('0.90 미만이면 +2');
  });
});
