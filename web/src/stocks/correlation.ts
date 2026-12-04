import type { CorrelationWindow, StockCorrelation } from './model.ts';

export const CORRELATION_WINDOW_LABELS: Readonly<Record<CorrelationWindow, string>> = { '3m': '3개월', '6m': '6개월', '1y': '1년' };

/** A correlation to two decimals with a real minus sign; — when not measured. */
export function correlationText(value: number | null): string {
  if (value === null) return '—';
  const text = Math.abs(value).toFixed(2);
  return value < 0 && text !== '0.00' ? `−${text}` : text;
}

/** An effective number of symbols to one decimal. */
export function effectiveText(value: number | null): string {
  return value === null ? '—' : value.toFixed(1);
}

/** A share in whole percent. */
export function shareText(value: number | null): string {
  return value === null ? '—' : `${Math.round(value * 100)}%`;
}

/** The cell shade of a correlation: its hue by sign, stronger the further from zero; none when not measured. */
export function correlationShade(value: number | null): string | undefined {
  if (value === null) return undefined;
  const strength = Math.round(Math.min(1, Math.abs(value)) * 60);
  if (strength === 0) return undefined;
  return `color-mix(in srgb, var(${value > 0 ? '--corr-pos' : '--corr-neg'}) ${strength}%, transparent)`;
}

export interface CorrelationPair {
  a: string;
  b: string;
  value: number;
  count: number;
}

/** Every measured pair once, most correlated first; ties keep watchlist order. */
export function correlationPairs(data: StockCorrelation): CorrelationPair[] {
  const out: CorrelationPair[] = [];
  data.symbols.forEach((row, i) => {
    for (let j = i + 1; j < data.symbols.length; j++) {
      const value = data.matrix[i]?.[j] ?? null;
      if (value !== null) out.push({ a: row.symbol, b: data.symbols[j]?.symbol ?? '', value, count: data.counts[i]?.[j] ?? 0 });
    }
  });
  return out.sort((x, y) => y.value - x.value);
}

/** The pairs to list: up to n most correlated, and up to n least correlated among the rest, lowest first. */
export function extremePairs(pairs: readonly CorrelationPair[], n: number): { most: CorrelationPair[]; least: CorrelationPair[] } {
  return { most: pairs.slice(0, n), least: pairs.slice(Math.max(n, pairs.length - n)).reverse() };
}
