import type { GradeBacktest, GradeFactor, GradeFactorId, GradePoint, StockGrade, StockGradeValue } from './model.ts';
import { marketOf } from './stocks.ts';

/** Grades best first. */
export const GRADE_VALUES: readonly StockGradeValue[] = [3, 2, 1, 0, -1, -2, -3];

export const GRADE_NAMES: Readonly<Record<StockGradeValue, string>> = {
  3: '매우 우호적',
  2: '우호적',
  1: '약간 우호적',
  0: '중립',
  [-1]: '약간 비우호적',
  [-2]: '비우호적',
  [-3]: '매우 비우호적',
};

export const FACTOR_NAMES: Readonly<Record<GradeFactorId, string>> = {
  momentum: '모멘텀',
  revision: '어닝 리비전',
  value: '밸류',
  quality: '퀄리티',
  flow: '수급',
  chart: '차트',
};

/**
 * Why a factor has no value. `source`: the server has no feed for US stocks (empty: every stock has
 * one, so a `no-source` factor comes from a grade of the previous model); `data`: this symbol lacks the
 * input that day; `input`: what an `accumulating` factor's own input history needs.
 */
const MISSING_TEXT: Readonly<Record<GradeFactorId, { source: string; data: string; input: string }>> = {
  momentum: { source: '', data: '종가 자료가 없습니다', input: '12개월 수익률에 일봉 253개가 필요합니다' },
  revision: {
    source: '미국 종목은 증권사 컨센서스 자료가 없습니다',
    data: '45일 안의 컨센서스가 없습니다',
    input: '컨센서스를 30일 전 것과 비교합니다',
  },
  value: { source: '', data: 'EPS가 없습니다(컨센서스·재무 지표 모두 없음)', input: '' },
  quality: { source: '', data: 'ROE가 없습니다(재무 지표 없음 또는 자본잠식)', input: '' },
  flow: { source: '미국 종목은 투자자별 매매 자료가 없습니다', data: '전 20거래일 수급 자료가 없습니다', input: '전 20거래일 수급이 필요합니다' },
  chart: { source: '', data: '종가 자료가 없습니다', input: '일봉 120개가 필요합니다' },
};

/** Status of a factor without a value: "자료 없음", "출처 없음" or "쌓이는 중 (12거래일 더)". */
export function missingLabel(factor: GradeFactor): string {
  switch (factor.status) {
    case 'no-source':
      return '출처 없음';
    case 'accumulating': {
      const unit = factor.id === 'revision' && factor.waitFor === 'input' ? '일' : '거래일';
      return `쌓이는 중 (${factor.remaining ?? 0}${unit} 더)`;
    }
    default:
      return '자료 없음';
  }
}

function missingWhy(factor: GradeFactor, symbol: string): string {
  const text = MISSING_TEXT[factor.id];
  switch (factor.status) {
    case 'no-source':
      return marketOf(symbol) === 'US' && text.source !== '' ? text.source : '이 요인을 넣기 전에 매긴 등급입니다. 다음 등급 갱신 때 다시 계산합니다';
    case 'accumulating':
      return factor.waitFor === 'history' ? '자기 지난 값 60거래일 치가 모여야 순위를 매깁니다' : text.input;
    default:
      return text.data;
  }
}

/** `+3`, `0`, `−2` (a real minus sign). */
export function gradeText(grade: number): string {
  return grade > 0 ? `+${grade}` : grade < 0 ? `−${-grade}` : '0';
}

/** CSS suffix of the board-4 grade colours: `p3` … `0` … `m3`. */
export function gradeClass(grade: StockGradeValue): string {
  return grade > 0 ? `p${grade}` : grade < 0 ? `m${-grade}` : '0';
}

const PERCENT = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 1, minimumFractionDigits: 1 });

function signedPercent(fraction: number): string {
  const text = PERCENT.format(Math.abs(fraction * 100));
  return fraction > 0 ? `+${text}%` : fraction < 0 ? `−${text}%` : `${text}%`;
}

/** Where a percentile stands: "관심·보유 종목 중 상위 12%" or "지난 1년 중 하위 30%". */
export function standingText(percentile: number, basis: 'peers' | 'history'): string {
  const scope = basis === 'peers' ? '관심·보유 종목 중' : '지난 1년 중';
  return percentile >= 0.5
    ? `${scope} 상위 ${Math.max(1, Math.round((1 - percentile) * 100))}%`
    : `${scope} 하위 ${Math.max(1, Math.round(percentile * 100))}%`;
}

/** The inputs of an available factor in words. */
export function factorDetail(factor: GradeFactor): string {
  const m = factor.metrics;
  switch (factor.id) {
    case 'momentum':
      return m.return12m1m === undefined ? '' : `12개월 수익률(최근 1개월 제외) ${signedPercent(m.return12m1m)}`;
    case 'chart':
      return [
        m.ma60Gap === undefined ? null : `60일선 대비 ${signedPercent(m.ma60Gap)}`,
        m.high52Gap === undefined ? null : `52주 고점 대비 ${signedPercent(m.high52Gap)}`,
      ].filter((part) => part !== null).join(', ');
    case 'value':
      if (m.earningsYield === undefined) return '';
      if (m.eps12m !== undefined) {
        return m.earningsYield > 0 ? `12개월 선행 PER ${(1 / m.earningsYield).toFixed(1)}배` : '12개월 선행 EPS 적자 추정';
      }
      return m.earningsYield > 0 ? `PER ${(1 / m.earningsYield).toFixed(1)}배 (최근 실적)` : '최근 실적 적자';
    case 'quality':
      return m.roe === undefined ? '' : `ROE ${signedPercent(m.roe)}`;
    case 'revision': {
      const parts = [
        m.epsRevision === undefined ? null : `EPS 추정 ${signedPercent(m.epsRevision)}`,
        m.targetRevision === undefined ? null : `목표주가 ${signedPercent(m.targetRevision)}`,
      ].filter((part) => part !== null);
      return parts.length === 0 ? '' : `30일 동안 ${parts.join(', ')}`;
    }
    case 'flow':
      return m.netBuy20d === undefined ? '' : [
        `외국인·기관 20일 순매수 거래대금의 ${signedPercent(m.netBuy20d)}`,
        m.netBuy5d === undefined ? null : `5일 ${signedPercent(m.netBuy5d)}`,
      ].filter((part) => part !== null).join(', ');
    default:
      return '';
  }
}

export interface GradeReason {
  factor: GradeFactorId;
  name: string;
  detail: string;
  standing: string;
}

export interface GradeReasons {
  /** Factors in the favorable 40% (percentile 0.6 and up), strongest first. */
  plus: GradeReason[];
  /** Factors in the unfavorable 40% (0.4 and below), weakest first. */
  minus: GradeReason[];
  /** Factors in the middle. */
  neutral: GradeReason[];
  /** Factors without a value: their status in words (`label`) and why. */
  missing: { factor: GradeFactorId; name: string; label: string; why: string }[];
  /** How many of the factors the grade used. */
  used: number;
  total: number;
}

/** Sorts a grade's factors into the reasons for and against it. */
export function gradeReasons(grade: StockGrade): GradeReasons {
  const out: GradeReasons = { plus: [], minus: [], neutral: [], missing: [], used: 0, total: grade.factors.length };
  const scored: { reason: GradeReason; percentile: number }[] = [];
  for (const factor of grade.factors) {
    const name = FACTOR_NAMES[factor.id];
    if (factor.status !== 'ok' || factor.percentile === null || factor.basis === null) {
      out.missing.push({ factor: factor.id, name, label: missingLabel(factor), why: missingWhy(factor, grade.symbol) });
      continue;
    }
    out.used++;
    scored.push({
      percentile: factor.percentile,
      reason: { factor: factor.id, name, detail: factorDetail(factor), standing: standingText(factor.percentile, factor.basis) },
    });
  }
  scored.sort((a, b) => b.percentile - a.percentile);
  for (const { reason, percentile } of scored) {
    if (percentile >= 0.6) out.plus.push(reason);
    else if (percentile <= 0.4) out.minus.unshift(reason);
    else out.neutral.push(reason);
  }
  return out;
}

/** "관심·보유 12개 중 3위" or "자기 지난 1년(240일) 대비". */
export function basisText(grade: StockGrade): string {
  return grade.basis === 'peers' && grade.rank !== null
    ? `관심·보유 ${grade.count}개 중 ${grade.rank}위`
    : `자기 지난 1년(${grade.count}일) 대비`;
}

/** The change against the grade 30 days earlier. */
export function directionText(grade: StockGrade): string {
  if (grade.direction === null || grade.monthAgo === null) return '지난달 기록 없음';
  if (grade.direction === 'same') return '지난달과 같음';
  return `지난달 ${gradeText(grade.monthAgo.grade)}에서 ${grade.direction === 'up' ? '상승' : '하락'}`;
}

/** The hysteresis bounds around the current grade, e.g. "+2 경계 0.80 · 0.55 미만이면 0". */
export function hysteresisText(grade: StockGrade): string {
  const parts: string[] = [];
  if (grade.nextUp !== null) parts.push(`${gradeText(grade.grade + 1)} 경계 ${grade.nextUp.toFixed(2)}`);
  if (grade.fallBelow !== null) parts.push(`${grade.fallBelow.toFixed(2)} 미만이면 ${gradeText(grade.grade - 1)}`);
  return parts.join(' · ');
}

/** How many grades fall in each step, best first. */
export function gradeDistribution(grades: readonly StockGrade[]): { grade: StockGradeValue; count: number }[] {
  return GRADE_VALUES.map((value) => ({ grade: value, count: grades.filter((g) => g.grade === value).length }));
}

/** Indices of the first point of each month after the first, with the month label. */
export function monthTicks(points: readonly GradePoint[]): { index: number; label: string }[] {
  const out: { index: number; label: string }[] = [];
  for (let i = 1; i < points.length; i++) {
    const month = points[i]?.date.slice(0, 7);
    if (month !== undefined && month !== points[i - 1]?.date.slice(0, 7)) {
      out.push({ index: i, label: `${Number(month.slice(5, 7))}월` });
    }
  }
  return out;
}

/** A backtest return: "+1.7%", or "+1.7%p" for a difference of returns; "—" without observations. */
export function backtestReturnText(fraction: number | null, points = false): string {
  if (fraction === null) return '—';
  // Round to the shown 0.1% first so a tiny loss reads "0.0%", not "−0.0%".
  const text = signedPercent(Math.round(fraction * 1000) / 1000);
  return points ? `${text}p` : text;
}

/** The backtest's answer to "do the grades come out in order?". */
export function backtestVerdict(bt: GradeBacktest): string {
  switch (bt.recommended) {
    case 'seven':
      return '7단계 순서대로 성과가 나왔습니다.';
    case 'five':
      return '7단계 순서는 깨지고, 5단계(±3을 ±2에 합침)로 줄이면 순서가 맞습니다.';
    case 'none':
      return '7단계도 5단계도 등급 순서대로 성과가 나오지 않았습니다.';
    case 'insufficient':
      return '순서를 판정할 만큼 기록이 쌓이지 않았습니다.';
  }
}
