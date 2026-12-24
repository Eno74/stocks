import type {
  GradeBacktest,
  GradeBasis,
  GradeFactor,
  GradeFactorId,
  GradePoint,
  StockGrade,
  StockGradeValue,
} from './model.ts';
import { marketOf } from './stocks.ts';

/** Grades best first. */
export const GRADE_VALUES: readonly StockGradeValue[] = [2, 1, 0, -1, -2];

export const GRADE_NAMES: Readonly<Record<StockGradeValue, string>> = {
  2: '우호적',
  1: '약간 우호적',
  0: '중립',
  [-1]: '약간 비우호적',
  [-2]: '비우호적',
};

/** Tooltip of the strong mark (`StockGrade.strong`). */
export const STRONG_TITLE =
  '강력: 미국 종목 중 모멘텀 점수 상위 5%(0.95 이상). 지난 10년 백테스트에서 미국 등급 가운데 이 구간만 그냥 보유보다 ' +
  '뚜렷하게 앞섰습니다(+2 등급 전체는 차이가 작음). 등급 백테스트의 강력 줄에서 계속 확인합니다.';

export const FACTOR_NAMES: Readonly<Record<GradeFactorId, string>> = {
  momentum: '모멘텀',
  revision: '어닝 리비전',
  value: '밸류',
  quality: '퀄리티',
  flow: '수급',
};

/**
 * Why a factor has no value. `source`: the server has no feed for US stocks (empty: every stock has
 * one, so a `no-source` factor comes from a grade of the previous model); `data`: this symbol lacks the
 * input that day; `input`: what an `accumulating` factor's own input history needs.
 */
const MISSING_TEXT: Readonly<Record<GradeFactorId, { source: string; data: string; input: string }>> = {
  momentum: { source: '', data: '종가 자료가 없습니다', input: '12개월 수익률에 일봉 253개가 필요합니다' },
  revision: {
    source: '미국 종목은 Alpha Vantage EPS 추정치를 아직 받지 않았습니다(무료 한도로 하루 15종목씩, 관심 종목 먼저)',
    data: '45일 안의 컨센서스가 없습니다',
    input: '컨센서스를 30일 전 것과 비교합니다',
  },
  value: { source: '', data: 'EPS가 없습니다(컨센서스·재무 지표 모두 없음)', input: '' },
  quality: { source: '', data: 'ROE가 없습니다(재무 지표 없음 또는 자본잠식)', input: '' },
  flow: { source: '', data: '전 20거래일 수급 자료가 없습니다', input: '전 20거래일 수급이 필요합니다' },
};

/** US stocks have no investor-type flows: their flow factor is the FINRA short volume share. */
const US_FLOW_NAME = '공매도 비중';
const US_FLOW_MISSING = '전 20거래일 FINRA 공매도 자료가 없습니다(관심 종목과 비교군만 모읍니다)';

/**
 * Status of a factor without a value: "자료 없음", "출처 없음" or "쌓이는 중 (12거래일 더)". A preview
 * has no stored past to build up, so its accumulating factors say "비교 기록 없음" instead.
 */
export function missingLabel(factor: GradeFactor, preview = false): string {
  switch (factor.status) {
    case 'no-source':
      return '출처 없음';
    case 'accumulating': {
      if (preview && (factor.waitFor === 'history' || factor.id === 'revision')) return '비교 기록 없음';
      const unit = factor.id === 'revision' && factor.waitFor === 'input' ? '일' : '거래일';
      return `쌓이는 중 (${factor.remaining ?? 0}${unit} 더)`;
    }
    default:
      return '자료 없음';
  }
}

function missingWhy(factor: GradeFactor, grade: StockGrade): string {
  const text = MISSING_TEXT[factor.id];
  switch (factor.status) {
    case 'no-source':
      return marketOf(grade.symbol) === 'US' && text.source !== '' ? text.source : '이 요인을 넣기 전에 매긴 등급입니다. 다음 등급 갱신 때 다시 계산합니다';
    case 'accumulating':
      if (grade.preview && factor.waitFor === 'history') {
        return '이 요인 값이 있는 비교 종목이 10개보다 적어 자기 지난 값과 비교하는데, 추적하지 않는 종목이라 지난 값이 없습니다';
      }
      if (grade.preview && factor.id === 'revision') return '추적하지 않는 종목이라 30일 전 컨센서스가 없습니다';
      return factor.waitFor === 'history' ? '자기 지난 값 60거래일 치가 모여야 순위를 매깁니다' : text.input;
    default:
      return factor.id === 'flow' && marketOf(grade.symbol) === 'US' ? US_FLOW_MISSING : text.data;
  }
}

/**
 * Why a factor the grade does not average is shown only as reference: value and quality (both
 * markets) and the US short share did not separate returns over ten years; earnings revision and
 * domestic flows have too short a record to test (docs/grade-backtest-analysis.md).
 */
const REFERENCE_NO_SIGNAL = '참고만: 10년 백테스트에서 수익률을 가르지 못해 등급에 넣지 않습니다';
const REFERENCE_UNTESTED = '참고만: 검증할 만큼 기록이 쌓이지 않아 등급에 넣지 않습니다';

/** `+2`, `0`, `−2` (a real minus sign). */
export function gradeText(grade: number): string {
  return grade > 0 ? `+${grade}` : grade < 0 ? `−${-grade}` : '0';
}

/** CSS suffix of the board-4 grade colours: `p2` … `0` … `m2`. */
export function gradeClass(grade: StockGradeValue): string {
  return grade > 0 ? `p${grade}` : grade < 0 ? `m${-grade}` : '0';
}

const PERCENT = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 1, minimumFractionDigits: 1 });

function signedPercent(fraction: number): string {
  const text = PERCENT.format(Math.abs(fraction * 100));
  return fraction > 0 ? `+${text}%` : fraction < 0 ? `−${text}%` : `${text}%`;
}

function percent(fraction: number): string {
  return `${PERCENT.format(fraction * 100)}%`;
}

/** "상위 12%" or "하위 30%". */
function rankText(percentile: number): string {
  return percentile >= 0.5
    ? `상위 ${Math.max(1, Math.round((1 - percentile) * 100))}%`
    : `하위 ${Math.max(1, Math.round(percentile * 100))}%`;
}

/** The comparison set of a universe rank: "국내 대형주·관심 종목" or "미국 대형주·관심 종목". */
function universeName(symbol: string): string {
  return `${marketOf(symbol) === 'US' ? '미국' : '국내'} 대형주·관심 종목`;
}

/** Where a percentile stands: "관심 종목 중 상위 12%", "국내 대형주·관심 종목 중 상위 5%" or "지난 1년 중 하위 30%". */
export function standingText(percentile: number, basis: GradeBasis, symbol: string): string {
  const scope = basis === 'peers' ? '관심 종목 중' : basis === 'universe' ? `${universeName(symbol)} 중` : '지난 1년 중';
  return `${scope} ${rankText(percentile)}`;
}

/**
 * What the value and quality inputs are measured on: the analysts' next twelve months, or the figures of
 * the daily fundamentals (a domestic stock's last business report, KIS's latest results of a US one).
 */
export function factorBasis(factor: GradeFactor, symbol: string): string {
  const m = factor.metrics;
  if (factor.id === 'value' && m.earningsYield !== undefined && m.eps12m !== undefined) return '12개월 예상';
  if ((factor.id !== 'value' || m.earningsYield === undefined) && (factor.id !== 'quality' || m.roe === undefined)) return '';
  return marketOf(symbol) === 'US' ? '최근 실적' : '지난 사업연도';
}

/** The inputs of an available factor in words. */
export function factorDetail(factor: GradeFactor, symbol: string): string {
  const m = factor.metrics;
  switch (factor.id) {
    case 'momentum':
      return m.return12m1m === undefined ? '' : `12개월 수익률(최근 1개월 제외) ${signedPercent(m.return12m1m)}`;
    case 'value':
      if (m.earningsYield === undefined) return '';
      if (m.eps12m !== undefined) {
        return m.earningsYield > 0 ? `12개월 예상 PER ${(1 / m.earningsYield).toFixed(1)}배` : '12개월 예상 EPS 적자';
      }
      return m.earningsYield > 0
        ? `PER ${(1 / m.earningsYield).toFixed(1)}배 (${factorBasis(factor, symbol)})`
        : `${factorBasis(factor, symbol)} 적자`;
    case 'quality':
      return m.roe === undefined ? '' : `ROE ${signedPercent(m.roe)} (${factorBasis(factor, symbol)})`;
    case 'revision': {
      const parts = [
        m.epsRevision === undefined ? null : `EPS 추정 ${signedPercent(m.epsRevision)}`,
        m.targetRevision === undefined ? null : `목표주가 ${signedPercent(m.targetRevision)}`,
      ].filter((part) => part !== null);
      return parts.length === 0 ? '' : `30일 동안 ${parts.join(', ')}`;
    }
    case 'flow':
      if (m.shortShare20d !== undefined) {
        return [
          `FINRA 장외 거래 중 공매도 20일 ${percent(m.shortShare20d)}`,
          m.shortShare5d === undefined ? null : `5일 ${percent(m.shortShare5d)}`,
          '낮을수록 좋게 봄(미국은 투자자별 매매 자료가 없어 수급 대신)',
        ].filter((part) => part !== null).join(', ');
      }
      return m.netBuy20d === undefined ? '' : [
        `외국인·기관 20일 순매수 거래대금의 ${signedPercent(m.netBuy20d)}`,
        m.netBuy5d === undefined ? null : `5일 ${signedPercent(m.netBuy5d)}`,
      ].filter((part) => part !== null).join(', ');
    default:
      return '';
  }
}

/** The key input of an available factor in a few characters: "+34.2%", "PER 20.0배", "ROE +12.3%". */
export function factorValue(factor: GradeFactor): string {
  const m = factor.metrics;
  switch (factor.id) {
    case 'momentum':
      return m.return12m1m === undefined ? '' : signedPercent(m.return12m1m);
    case 'revision':
      return m.epsRevision !== undefined
        ? `EPS ${signedPercent(m.epsRevision)}`
        : m.targetRevision !== undefined ? `목표가 ${signedPercent(m.targetRevision)}` : '';
    case 'value':
      return m.earningsYield === undefined ? '' : m.earningsYield > 0 ? `PER ${(1 / m.earningsYield).toFixed(1)}배` : '적자';
    case 'quality':
      return m.roe === undefined ? '' : `ROE ${signedPercent(m.roe)}`;
    case 'flow':
      if (m.shortShare20d !== undefined) return `공매도 ${percent(m.shortShare20d)}`;
      return m.netBuy20d === undefined ? '' : `순매수 ${signedPercent(m.netBuy20d)}`;
    default:
      return '';
  }
}

/** `plus`: favorable 40% (percentile 0.6 and up); `minus`: unfavorable 40% (0.4 and below). */
export type FactorTone = 'plus' | 'neutral' | 'minus' | 'missing';

const TONE_LABELS = { plus: '좋음', neutral: '보통', minus: '나쁨' } as const;

export interface FactorRow {
  factor: GradeFactorId;
  name: string;
  /** False for a factor the grade does not average, shown as reference. */
  graded: boolean;
  tone: FactorTone;
  /** 0..1 (1 best), null when the factor has no value. */
  percentile: number | null;
  /** "좋음"/"보통"/"나쁨", or the missing status ("자료 없음", "출처 없음", "쌓이는 중 (…)"). */
  label: string;
  /** "상위 9%" ("상위 9% · 1년" against the symbol's own past); empty when missing. */
  rank: string;
  /** factorValue; also on a missing factor whose value waits for its own history, else empty. */
  value: string;
  /** factorBasis: "12개월 예상", "지난 사업연도"; empty for the other factors. */
  basis: string;
  /**
   * The expanded text: the inputs in words and the full standing, or why the factor is missing; a
   * reference factor ends with why the grade leaves it out.
   */
  detail: string;
}

export interface FactorSummary {
  /** Every factor, in the server's display order. */
  rows: FactorRow[];
  /** How many of the `total` graded factors have a value, so the grade used them. */
  used: number;
  total: number;
}

/** Each factor's own result for the grade card. */
export function factorSummary(grade: StockGrade): FactorSummary {
  const rows = grade.factors.map((factor): FactorRow => {
    const name = factor.id === 'flow' && marketOf(grade.symbol) === 'US' ? US_FLOW_NAME : FACTOR_NAMES[factor.id];
    const reference = factor.graded
      ? ''
      : factor.id === 'value' || factor.id === 'quality' || (factor.id === 'flow' && marketOf(grade.symbol) === 'US')
        ? REFERENCE_NO_SIGNAL
        : REFERENCE_UNTESTED;
    const detailOf = (standing: string) => [factorDetail(factor, grade.symbol), standing, reference].filter((part) => part !== '').join(' · ');
    if (factor.status !== 'ok' || factor.percentile === null || factor.basis === null) {
      return {
        factor: factor.id, name, graded: factor.graded, tone: 'missing', percentile: null,
        label: missingLabel(factor, grade.preview), rank: '', value: factorValue(factor),
        basis: factorBasis(factor, grade.symbol), detail: detailOf(missingWhy(factor, grade)),
      };
    }
    const p = factor.percentile;
    const tone = p >= 0.6 ? 'plus' : p <= 0.4 ? 'minus' : 'neutral';
    return {
      factor: factor.id, name, graded: factor.graded, tone, percentile: p, label: TONE_LABELS[tone],
      rank: factor.basis === 'history' ? `${rankText(p)} · 1년` : rankText(p), value: factorValue(factor),
      basis: factorBasis(factor, grade.symbol), detail: detailOf(standingText(p, factor.basis, grade.symbol)),
    };
  });
  const graded = rows.filter((r) => r.graded);
  return { rows, used: graded.filter((r) => r.tone !== 'missing').length, total: graded.length };
}

/** The names of the factors a grade averaged: its graded factors that had a value that day. */
function usedFactorNames(grade: StockGrade): string[] {
  return factorSummary(grade).rows.filter((r) => r.graded && r.tone !== 'missing').map((r) => r.name);
}

/**
 * What a grade is called, by what it was made of: "모멘텀 등급" when one factor made it (every grade
 * since model 7), "종합 등급" only when it averaged several (a grade cached from model 6), and "등급"
 * without a grade.
 */
export function gradeTitle(grade: StockGrade | null | undefined): string {
  if (grade === null || grade === undefined) return '등급';
  const used = usedFactorNames(grade);
  return used.length === 1 ? `${used[0]} 등급` : '종합 등급';
}

/** One line on what the grade was made of, and why it is one factor alone. */
export function gradeMakeup(grade: StockGrade): string {
  const used = usedFactorNames(grade);
  if (used.length > 1) return `${used.join('·')} ${used.length}개 요인의 순위를 같은 비중으로 평균한 등급입니다.`;
  return `${used[0] ?? '모멘텀'} 한 요인의 순위만으로 매긴 등급입니다. 다른 요인은 검증에서 수익률을 가르지 못했거나 검증할 기록이 모자라 참고로만 보여 줍니다.`;
}

/**
 * "관심 종목 12개 중 3위", "관심 종목 12개와 견줘 13개 중 3위" (a preview, counted with them), "국내 대형주·관심
 * 종목 125개 중 3위" or "자기 지난 1년(240일) 대비".
 */
export function basisText(grade: StockGrade): string {
  if (grade.rank === null || grade.basis === 'history') return `자기 지난 1년(${grade.count}일) 대비`;
  if (grade.basis === 'universe') return `${universeName(grade.symbol)} ${grade.count}개 중 ${grade.rank}위`;
  return grade.preview
    ? `관심 종목 ${grade.count - 1}개와 견줘 ${grade.count}개 중 ${grade.rank}위`
    : `관심 종목 ${grade.count}개 중 ${grade.rank}위`;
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

/** A correlation to three places with its sign: "+0.021", "0.000"; "—" without a value. */
export function correlationText(value: number | null): string {
  if (value === null) return '—';
  const text = Math.abs(value).toFixed(3);
  return text === '0.000' ? text : value > 0 ? `+${text}` : `−${text}`;
}

/** A t-statistic: "t 2.3", "t −0.7"; empty when there were too few dates for one. */
export function tText(t: number | null): string {
  if (t === null) return '';
  const text = Math.abs(t).toFixed(1);
  return t < 0 && text !== '0.0' ? `t −${text}` : `t ${text}`;
}

/** The backtest's answer to "do the grades tell returns apart?", from the t-statistics, not a strict order. */
export function backtestVerdict(bt: GradeBacktest): string {
  switch (bt.verdict) {
    case 'ranked':
      return '등급이 높을수록 수익률이 높았습니다. 등급과 수익률의 순위 상관이 우연으로 보기 어려운 수준입니다(t 2 이상).';
    case 'ends':
      return '맨 위 등급이 맨 아래 등급을 뚜렷하게 앞섰습니다(t 2 이상). 가운데 등급끼리는 구별되지 않았습니다.';
    case 'none':
      return '이 기간에는 등급에 따른 수익률 차이가 우연과 구별되지 않았습니다(t 2 미만).';
    case 'insufficient':
      return '판정할 만큼 기록이 쌓이지 않았습니다(매수일 20번 이상 필요).';
  }
}
