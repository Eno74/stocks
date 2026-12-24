import { describe, expect, it } from 'vitest';
import {
  basisText, correlationText, directionText, factorDetail, factorSummary, gradeMakeup, gradeText, gradeTitle, hysteresisText,
  standingText, tText,
} from './grades.ts';
import type { GradeFactor, StockGrade } from './model.ts';

const UNTESTED = '참고만: 검증할 만큼 기록이 쌓이지 않아 등급에 넣지 않습니다';
const NO_SIGNAL = '참고만: 10년 백테스트에서 수익률을 가르지 못해 등급에 넣지 않습니다';
const ONE_FACTOR = '모멘텀 한 요인의 순위만으로 매긴 등급입니다. 다른 요인은 검증에서 수익률을 가르지 못했거나 검증할 기록이 모자라 참고로만 보여 줍니다.';

/** Graded as a domestic grade cached from model 6 was: momentum, value and quality averaged. */
function isGraded(id: GradeFactor['id']): boolean {
  return id === 'momentum' || id === 'value' || id === 'quality';
}

function factor(id: GradeFactor['id'], percentile: number | null, metrics: GradeFactor['metrics'] = {}): GradeFactor {
  const graded = isGraded(id);
  if (percentile === null) {
    return { id, graded, status: id === 'flow' ? 'no-source' : 'no-data', percentile: null, basis: null, metrics: {}, remaining: null, waitFor: null };
  }
  return { id, graded, status: 'ok', percentile, basis: 'peers', metrics, remaining: null, waitFor: null };
}

function waiting(id: GradeFactor['id'], remaining: number, waitFor: 'history' | 'input'): GradeFactor {
  return { id, graded: isGraded(id), status: 'accumulating', percentile: null, basis: null, metrics: {}, remaining, waitFor };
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
  ],
  strong: false,
  preview: false,
};

describe('grade factors', () => {
  it('shows every factor in order with its verdict, rank and key input, and why the missing ones are missing', () => {
    const summary = factorSummary(grade);
    expect(summary.rows.map((r) => [r.name, r.tone, r.label, r.rank, r.value, r.detail])).toEqual([
      ['모멘텀', 'plus', '좋음', '상위 9%', '+34.2%', '12개월 수익률(최근 1개월 제외) +34.2% · 관심 종목 중 상위 9%'],
      ['어닝 리비전', 'missing', '자료 없음', '', '', `45일 안의 컨센서스가 없습니다 · ${UNTESTED}`],
      ['밸류', 'minus', '나쁨', '하위 20%', 'PER 20.0배', '12개월 예상 PER 20.0배 · 관심 종목 중 하위 20%'],
      ['퀄리티', 'plus', '좋음', '상위 25%', 'ROE +12.3%', 'ROE +12.3% (지난 사업연도) · 관심 종목 중 상위 25%'],
      ['수급', 'missing', '출처 없음', '', '', `이 요인을 넣기 전에 매긴 등급입니다. 다음 등급 갱신 때 다시 계산합니다 · ${UNTESTED}`],
    ]);
    // The grade averages three factors; revision and flows are reference rows.
    expect([summary.used, summary.total]).toEqual([3, 3]);
    expect(summary.rows.map((r) => r.graded)).toEqual([true, false, true, true, false]);
  });

  it('marks the middle as 보통, a rank against the own past, and the revision and flow inputs', () => {
    const factors: GradeFactor[] = [
      { ...factor('momentum', 0.5, { return12m1m: -0.05 }), basis: 'history' },
      factor('revision', 0.7, { epsRevision: 0.031, targetRevision: 0.02 }),
      factor('value', 0.45, { earningsYield: -0.01, eps12m: -200 }),
      factor('quality', 0.1, {}),
      factor('flow', 0.65, { netBuy20d: 0.012 }),
    ];
    const rows = factorSummary({ ...grade, factors }).rows;
    expect(rows.map((r) => [r.label, r.rank, r.value])).toEqual([
      ['보통', '상위 50% · 1년', '−5.0%'],
      ['좋음', '상위 30%', 'EPS +3.1%'],
      ['보통', '하위 45%', '적자'],
      ['나쁨', '하위 10%', ''],
      ['좋음', '상위 35%', '순매수 +1.2%'],
    ]);
    expect(rows[3]?.detail).toBe('관심 종목 중 하위 10%');
  });

  it('says what accumulating factors wait for, in calendar days for the consensus and trading days otherwise', () => {
    const factors = grade.factors.map((f) =>
      f.id === 'revision'
        ? waiting('revision', 30, 'input')
        : f.id === 'quality' ? { ...waiting('quality', 59, 'history'), metrics: { roe: 0.1 } } : f);
    const summary = factorSummary({ ...grade, factors });
    expect(summary.rows.filter((r) => r.tone === 'missing').map((r) => [r.name, r.label, r.value, r.detail])).toEqual([
      ['어닝 리비전', '쌓이는 중 (30일 더)', '', `컨센서스를 30일 전 것과 비교합니다 · ${UNTESTED}`],
      ['퀄리티', '쌓이는 중 (59거래일 더)', 'ROE +10.0%', 'ROE +10.0% (지난 사업연도) · 자기 지난 값 60거래일 치가 모여야 순위를 매깁니다'],
      ['수급', '출처 없음', '', `이 요인을 넣기 전에 매긴 등급입니다. 다음 등급 갱신 때 다시 계산합니다 · ${UNTESTED}`],
    ]);
    expect(summary.used).toBe(2);
  });

  it('says a preview has no past to rank against instead of counting days that will not come', () => {
    const factors = grade.factors.map((f) =>
      f.id === 'revision'
        ? waiting('revision', 30, 'input')
        : f.id === 'quality' ? { ...waiting('quality', 59, 'history'), metrics: { roe: 0.1 } } : f);
    const rows = factorSummary({ ...grade, preview: true, factors }).rows;
    expect([rows[1], rows[3]].map((r) => [r?.label, r?.value, r?.detail])).toEqual([
      ['비교 기록 없음', '', `추적하지 않는 종목이라 30일 전 컨센서스가 없습니다 · ${UNTESTED}`],
      ['비교 기록 없음', 'ROE +10.0%',
        'ROE +10.0% (지난 사업연도) · 이 요인 값이 있는 비교 종목이 10개보다 적어 자기 지난 값과 비교하는데, 추적하지 않는 종목이라 지난 값이 없습니다'],
    ]);
  });

  it('calls a grade composite only when it averaged several factors', () => {
    expect(gradeTitle(grade)).toBe('종합 등급');
    expect(gradeMakeup(grade)).toBe('모멘텀·밸류·퀄리티 3개 요인의 순위를 같은 비중으로 평균한 등급입니다.');
    // A grade of either market is momentum alone, whatever reference factors have values.
    for (const symbol of ['005930', 'AAPL']) {
      const one = { ...grade, symbol, factors: grade.factors.map((f) => ({ ...f, graded: f.id === 'momentum' })) };
      expect(gradeTitle(one)).toBe('모멘텀 등급');
      expect(gradeMakeup(one)).toBe(ONE_FACTOR);
    }
    expect(gradeTitle(undefined)).toBe('등급');
  });

  it('marks domestic value and quality as reference that did not separate returns', () => {
    const factors = grade.factors.map((f) => ({ ...f, graded: f.id === 'momentum' }));
    const kr = factorSummary({ ...grade, factors });
    expect([kr.used, kr.total]).toEqual([1, 1]);
    expect(kr.rows.slice(1).map((r) => r.detail)).toEqual([
      `45일 안의 컨센서스가 없습니다 · ${UNTESTED}`,
      `12개월 예상 PER 20.0배 · 관심 종목 중 하위 20% · ${NO_SIGNAL}`,
      `ROE +12.3% (지난 사업연도) · 관심 종목 중 상위 25% · ${NO_SIGNAL}`,
      `이 요인을 넣기 전에 매긴 등급입니다. 다음 등급 갱신 때 다시 계산합니다 · ${UNTESTED}`,
    ]);
  });

  it('names the US stand-ins and marks every US factor but momentum as reference', () => {
    const factors = grade.factors.map((f) => ({
      ...(f.id === 'revision'
        ? { ...f, status: 'no-source' as const }
        : f.id === 'flow' ? factor('flow', 0.7, { shortShare20d: 0.283, shortShare5d: 0.25 }) : f),
      graded: f.id === 'momentum',
    }));
    const us = factorSummary({ ...grade, symbol: 'AAPL', factors });
    expect([us.used, us.total]).toEqual([1, 1]);
    expect(us.rows[1]?.detail).toBe(
      `미국 종목은 Alpha Vantage EPS 추정치를 아직 받지 않았습니다(무료 한도로 하루 15종목씩, 관심 종목 먼저) · ${UNTESTED}`);
    expect(us.rows[2]?.detail).toBe(`12개월 예상 PER 20.0배 · 관심 종목 중 하위 20% · ${NO_SIGNAL}`);
    expect([us.rows[4]?.name, us.rows[4]?.value, us.rows[4]?.label]).toEqual(['공매도 비중', '공매도 28.3%', '좋음']);
    expect(us.rows[4]?.detail).toBe(
      `FINRA 장외 거래 중 공매도 20일 28.3%, 5일 25.0%, 낮을수록 좋게 봄(미국은 투자자별 매매 자료가 없어 수급 대신) · 관심 종목 중 상위 30% · ${NO_SIGNAL}`);
    const none = factorSummary({ ...grade, symbol: 'AAPL', factors: factors.map((f) => (f.id === 'flow' ? { ...f, status: 'no-data' as const, percentile: null, basis: null, metrics: {} } : f)) });
    expect([none.rows[4]?.label, none.rows[4]?.detail])
      .toEqual(['자료 없음', `전 20거래일 FINRA 공매도 자료가 없습니다(관심 종목과 비교군만 모읍니다) · ${NO_SIGNAL}`]);
    expect(factorDetail(factor('flow', 0.8, { netBuy20d: 0.031, netBuy5d: -0.012 }), '005930'))
      .toBe('외국인·기관 20일 순매수 거래대금의 +3.1%, 5일 −1.2%');
  });

  it('counts a preview apart from the tracked symbols it is ranked among, and names a universe rank', () => {
    expect(basisText(grade)).toBe('관심 종목 12개 중 4위');
    expect(basisText({ ...grade, preview: true, count: 13 })).toBe('관심 종목 12개와 견줘 13개 중 4위');
    expect(basisText({ ...grade, basis: 'universe', count: 125 })).toBe('국내 대형주·관심 종목 125개 중 4위');
    expect(basisText({ ...grade, symbol: 'MSFT', basis: 'universe', count: 104, preview: true }))
      .toBe('미국 대형주·관심 종목 104개 중 4위');
    const factors = grade.factors.map((f) => (f.basis === 'peers' ? { ...f, basis: 'universe' as const } : f));
    expect(factorSummary({ ...grade, basis: 'universe', factors }).rows.slice(2, 4).map((r) => [r.rank, r.detail])).toEqual([
      ['하위 20%', '12개월 예상 PER 20.0배 · 국내 대형주·관심 종목 중 하위 20%'],
      ['상위 25%', 'ROE +12.3% (지난 사업연도) · 국내 대형주·관심 종목 중 상위 25%'],
    ]);
  });

  it('words a value factor on trailing EPS apart from the forward estimate', () => {
    expect(factorDetail(factor('value', 0.5, { earningsYield: 0.1, epsTrailing: 8 }), 'AAPL')).toBe('PER 10.0배 (최근 실적)');
    expect(factorDetail(factor('value', 0.5, { earningsYield: 0.1, epsTrailing: 8 }), '005930')).toBe('PER 10.0배 (지난 사업연도)');
    expect(factorDetail(factor('value', 0.5, { earningsYield: -0.02, epsTrailing: -2 }), 'AAPL')).toBe('최근 실적 적자');
  });

  it('words the grade, its standing, direction and hysteresis bounds', () => {
    expect([gradeText(2), gradeText(0), gradeText(-2)]).toEqual(['+2', '0', '−2']);
    expect(standingText(0.999, 'history', '005930')).toBe('지난 1년 중 상위 1%');
    expect(standingText(0.3, 'history', '005930')).toBe('지난 1년 중 하위 30%');
    expect(directionText(grade)).toBe('지난달 −1에서 상승');
    expect(directionText({ ...grade, direction: null, monthAgo: null })).toBe('지난달 기록 없음');
    expect(hysteresisText(grade)).toBe('+2 경계 0.80 · 0.55 미만이면 0');
    expect(hysteresisText({ ...grade, grade: 2, nextUp: null, fallBelow: 0.75 })).toBe('0.75 미만이면 +1');
  });

  it('words the backtest statistics with a real minus sign and no negative zero', () => {
    expect([correlationText(0.0214), correlationText(-0.0049), correlationText(-0.0001), correlationText(null)])
      .toEqual(['+0.021', '−0.005', '0.000', '—']);
    expect([tText(2.26), tText(-0.72), tText(-0.04), tText(null)]).toEqual(['t 2.3', 't −0.7', 't 0.0', '']);
  });
});
