import type { EconomyIndicator } from './model.ts';

/** Name fragments of the ECOS indicators the home tab shows. */
const ECONOMY_PICKS: readonly string[] = ['기준금리', '원/달러', '소비자물가지수', '국고채'];

/** For each pick, the name of the first indicator whose name contains it. */
export function economyNamesOf(indicators: readonly EconomyIndicator[]): string[] {
  const names: string[] = [];
  for (const fragment of ECONOMY_PICKS) {
    const found = indicators.find((i) => i.name.includes(fragment) && !names.includes(i.name));
    if (found !== undefined) names.push(found.name);
  }
  return names;
}

/** 20251119 → 2025.11.19, 202510 → 2025.10, 2025Q3 → 2025 3분기, anything else as given. */
export function formatEconomyPeriod(period: string): string {
  let m = /^(\d{4})(\d{2})(\d{2})$/.exec(period);
  if (m !== null) return `${m[1]}.${m[2]}.${m[3]}`;
  m = /^(\d{4})(\d{2})$/.exec(period);
  if (m !== null) return `${m[1]}.${m[2]}`;
  m = /^(\d{4})Q([1-4])$/.exec(period);
  if (m !== null) return `${m[1]} ${m[2]}분기`;
  return period;
}

export function formatEconomyValue(indicator: EconomyIndicator): string {
  if (indicator.value === null) return '—';
  const text = indicator.value.toLocaleString('ko-KR', { maximumFractionDigits: 2 });
  return indicator.unit === '' ? text : `${text} ${indicator.unit}`;
}
