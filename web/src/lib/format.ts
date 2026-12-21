// Number rules every card follows (Figma 시안 v1, card rules §3): signs are '+' and the true
// minus '−', a missing value is '—', big amounts keep about three significant digits.

export type Currency = 'KRW' | 'USD';

/** A value that is not there: blank, zero-for-unknown and N/A all show this. */
export const MISSING = '—';

/** The minus sign (U+2212); a hyphen is narrower than '+' and breaks the tabular columns. */
export const MINUS = '−';

const WHOLE = new Intl.NumberFormat('en-US', { maximumFractionDigits: 0 });
const DIGITS = [0, 1, 2].map((digits) => new Intl.NumberFormat('en-US', { minimumFractionDigits: digits, maximumFractionDigits: digits }));

/** abs with `digits` decimals and thousands commas: 1,234.5. */
export function formatFixed(value: number, digits: 0 | 1 | 2): string {
  return (DIGITS[digits] as Intl.NumberFormat).format(value);
}

/**
 * text with the sign of value: "+1.95", "−0.31"; a value that rounds to zero in text stays unsigned.
 * `zero` is the text value rounds to at the shown precision.
 */
function withSign(value: number, text: string, zero: string): string {
  if (text === zero || value === 0) return text;
  return `${value > 0 ? '+' : MINUS}${text}`;
}

export type Tone = 'up' | 'down' | 'flat';

/**
 * Direction of a signed figure as it is shown with `digits` decimals: a value that rounds to
 * zero is flat, like its unsigned text, so a grey 0.00% never turns red or blue.
 */
export function toneAt(value: number | null, digits: 0 | 1 | 2): Tone {
  if (value === null || value === 0 || formatFixed(Math.abs(value), digits) === formatFixed(0, digits)) return 'flat';
  return value > 0 ? 'up' : 'down';
}

/** A signed number with `digits` decimals: +1.30, −0.12, 0.00. */
export function formatSigned(value: number, digits: 0 | 1 | 2): string {
  return withSign(value, formatFixed(Math.abs(value), digits), formatFixed(0, digits));
}

/** A change in percent, always signed with two decimals: +1.95%, −0.31%, 0.00%; null is "—". */
export function formatChangeRate(rate: number | null): string {
  return rate === null ? MISSING : `${formatSigned(rate, 2)}%`;
}

/** A difference of two percentages, one decimal: +1.2%p, −0.4%p, 0.0%p. */
export function formatPointChange(points: number | null): string {
  return points === null ? MISSING : `${formatSigned(points, 1)}%p`;
}

/** A multiple with one decimal: 14.2배. */
export function formatMultiple(value: number | null): string {
  return value === null ? MISSING : `${formatFixed(value, 1)}배`;
}

/** About three significant digits: 1.24, 12.4, 124, 3,240. */
function significant(value: number): string {
  if (value >= 99.95) return WHOLE.format(value);
  if (value >= 9.995) return formatFixed(value, 1);
  return formatFixed(value, 2);
}

const KRW_UNITS: readonly [number, string][] = [[1e12, '조'], [1e8, '억'], [1e4, '만']];
const USD_UNITS: readonly [number, string][] = [[1e12, 'T'], [1e9, 'B'], [1e6, 'M'], [1e3, 'K']];

function largeAbs(abs: number, currency: Currency): string {
  const units = currency === 'KRW' ? KRW_UNITS : USD_UNITS;
  for (const [size, unit] of units) {
    // A value that rounds up into the unit (9,999.6억) is shown in it.
    if (abs >= size * 0.99995) return currency === 'KRW' ? `${significant(abs / size)}${unit}` : `$${significant(abs / size)}${unit}`;
  }
  return currency === 'KRW' ? `${WHOLE.format(abs)}원` : `$${WHOLE.format(abs)}`;
}

/**
 * A big amount of money in about three significant digits: 12.4조, 3,240억, 820만, 5,000원;
 * $48.2B, $3.45M, $56.0K, $789. `signed` adds '+' or '−'; zero is 0원 or $0.
 */
export function formatLargeAmount(value: number, currency: Currency, signed = false): string {
  const text = largeAbs(Math.abs(value), currency);
  if (value === 0) return text;
  if (value < 0) return `${MINUS}${text}`;
  return signed ? `+${text}` : text;
}

/**
 * How every screen names a stock: "삼성전자(005930)", "애플(AAPL)", or the symbol alone while its name is
 * unknown. The server's alerts write the same (internal/shared StockLabel).
 */
export function stockLabel(symbol: string, name?: string | null): string {
  const n = name?.trim();
  return n === undefined || n === '' || n === symbol ? symbol : `${n}(${symbol})`;
}

/** A won price without decimals: 94,100원; `unit: false` drops 원 inside tables whose header names it. */
export function formatKrw(value: number, unit = true): string {
  const text = WHOLE.format(Math.abs(value));
  return `${value < 0 ? MINUS : ''}${text}${unit ? '원' : ''}`;
}

/** A dollar price with two decimals: $204.18. */
export function formatUsd(value: number): string {
  return `${value < 0 ? MINUS : ''}$${formatFixed(Math.abs(value), 2)}`;
}

