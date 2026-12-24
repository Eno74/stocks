// Multiple valuation band card (#35): labels, cell text and the drawing ranges.
import { formatMultiple, MISSING } from '../lib/format.ts';
import { fundamentalsBasis, missingReason } from './fundamentals.ts';
import type { FundamentalsSnapshot, StockValuation, ValuationBand, ValuationMetric, ValuationMetricId, ValuationPoint } from './model.ts';

export const METRIC_LABELS: Readonly<Record<ValuationMetricId, string>> = {
  per: 'PER',
  pbr: 'PBR',
  psr: 'PSR',
  evEbitda: 'EV/EBITDA',
};

/** "18.3배", "142배" from 100 on; "—" without a value. */
export function multipleText(v: number | null): string {
  if (v === null) return '—';
  return v >= 100 ? `${Math.round(v)}배` : `${v.toFixed(1)}배`;
}

/** Why a multiple has no current value, in the card's words. */
export function missingText(m: ValuationMetric): string {
  switch (m.missing) {
    case 'deficit':
      return m.id === 'evEbitda' ? 'EBITDA 적자' : '적자';
    case 'impaired':
      return '자본잠식';
    case 'negative-ev':
      return '현금이 시총+부채보다 많음';
    default:
      return '재무 자료 없음';
  }
}

/** Whether the answer has multiples: the bands' own, on the last four quarters; false without filed quarters or closes. */
export function hasMultiples(data: StockValuation | null): data is StockValuation {
  return data?.tracked === true && data.quarters > 0 && data.date !== null;
}

/** A row of the value summary: a multiple now, what it is measured on and where it stands in its five years. */
export interface MultipleRow {
  id: 'per' | 'pbr';
  label: string;
  /** "최근 4분기", "2025년 실적"; "" while nothing is known. */
  basis: string;
  current: string;
  position: string;
}

const BAND_BASIS = { per: '최근 4분기', pbr: '최근 분기 말' } as const;

/**
 * PER and PBR of the value summary. The bands' own multiples when there are any; while their statements are
 * still being fetched (`waiting`) none, so the yearly figure never stands where the four quarters' will;
 * for a stock without filed quarters the daily fundamentals', named by what they are measured on.
 */
export function multipleRows(data: StockValuation | null, waiting: boolean, latest: FundamentalsSnapshot | null): MultipleRow[] {
  const yearly = latest === null ? null : fundamentalsBasis(latest);
  return (['per', 'pbr'] as const).map((id) => {
    const row = { id, label: METRIC_LABELS[id] };
    if (hasMultiples(data)) {
      const metric = data.metrics.find((m) => m.id === id);
      return {
        ...row,
        basis: BAND_BASIS[id],
        current: metric === undefined ? MISSING : metric.current === null ? missingText(metric) : multipleText(metric.current),
        position: rankText(metric === undefined || metric.current === null ? null : bandOf(metric, 5)?.rank ?? null),
      };
    }
    if (waiting) return { ...row, basis: BAND_BASIS[id], current: '받는 중', position: MISSING };
    const value = latest?.[id] ?? null;
    const why = latest === null ? null : missingReason(latest, id);
    return { ...row, basis: yearly?.[id] ?? '', current: value === null ? why ?? MISSING : formatMultiple(value), position: MISSING };
  });
}

/** Two PERs on the same earnings may lie this far apart: the header's price is the morning's quote, the bands' the last close. */
const SAME_PER = 0.05;

/**
 * Whether the header's PER is on other earnings than the summary's PER row: the two lie further apart than
 * their prices explain, or one is a loss. A side with neither a figure nor a loss says nothing, so it is no
 * difference.
 */
export function perDiffers(row: MultipleRow | undefined, latest: FundamentalsSnapshot | null): boolean {
  if (row === undefined || latest === null) return false;
  const loss = latest.missing.per === 'deficit';
  const table = Number.parseFloat(row.current);
  if (row.current === '적자') return latest.per !== null;
  if (Number.isNaN(table)) return false;
  return latest.per === null ? loss : Math.abs(latest.per / table - 1) > SAME_PER;
}

/** Where the current value lies among the band's days: "하위 23%" up to the middle, "상위 8%" above it. */
export function rankText(rank: number | null): string {
  if (rank === null) return '—';
  const pct = Math.round(rank * 100);
  return pct <= 50 ? `하위 ${pct}%` : `상위 ${100 - pct}%`;
}

/** 'low' in the bottom fifth of the band, 'high' in the top fifth, else 'mid'. */
export function rankTone(rank: number | null): 'low' | 'mid' | 'high' {
  if (rank === null || (rank > 0.2 && rank < 0.8)) return 'mid';
  return rank <= 0.2 ? 'low' : 'high';
}

/** The band of years, if the metric has one. */
export function bandOf(m: ValuationMetric, years: number): ValuationBand | null {
  return m.bands.find((b) => b.years === years) ?? null;
}

/** The value range a band bar spans: its 10th to 90th percentile and the current value, with a margin. */
export function barRange(band: ValuationBand, current: number | null): { lo: number; hi: number } | null {
  if (band.p10 === null || band.p90 === null) return null;
  const lo = Math.min(band.p10, current ?? band.p10);
  const hi = Math.max(band.p90, current ?? band.p90);
  const pad = (hi - lo) * 0.08 || Math.abs(hi) * 0.1 || 1;
  return { lo: Math.max(0, lo - pad), hi: hi + pad };
}

/** One metric's monthly values within years before the answer's date, oldest first. */
export function windowSeries(data: StockValuation, id: ValuationMetricId, years: number): { date: string; value: number }[] {
  if (data.date === null) return [];
  const from = `${Number(data.date.slice(0, 4)) - years}${data.date.slice(4)}`;
  return data.series.flatMap((p: ValuationPoint) => {
    const value = p[id];
    return p.date > from && value !== null ? [{ date: p.date, value }] : [];
  });
}

/** Months further apart than this broke the series: the multiple was undefined (a loss) or unknown between. */
const GAP_DAYS = 40;

/** The window's points split where months are missing, each run non-empty. */
export function trendSegments<P extends { date: string }>(points: readonly P[]): [P, ...P[]][] {
  const out: [P, ...P[]][] = [];
  for (const p of points) {
    const run = out.at(-1);
    const tail = run?.at(-1);
    if (run === undefined || tail === undefined || Date.parse(p.date) - Date.parse(tail.date) > GAP_DAYS * 86_400_000) out.push([p]);
    else run.push(p);
  }
  return out;
}

/** "2026.03" for a quarter ending 2026-03-31. */
export function quarterText(end: string): string {
  return end.slice(0, 7).replace('-', '.');
}
