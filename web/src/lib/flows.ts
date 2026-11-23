const WHOLE = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 0 });
const ONE_DIGIT = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 1, maximumFractionDigits: 1 });
const TWO_DIGITS = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 2, maximumFractionDigits: 2 });

/** A signed KRW amount: +1.23조원, −4,264억원, +3.5억원; under 0.05억 is 0원. */
export function formatFlowAmount(value: number): string {
  const abs = Math.abs(value);
  if (abs < 5e6) return '0원';
  const text = abs >= 1e12 ? `${TWO_DIGITS.format(abs / 1e12)}조원`
    : abs >= 1e9 ? `${WHOLE.format(abs / 1e8)}억원`
      : `${ONE_DIGIT.format(abs / 1e8)}억원`;
  return `${value > 0 ? '+' : '−'}${text}`;
}

/** Shares, in 만 from ten thousand: 8,434만 주, 2,500주; signed: +18만 주, −300주, 0주. */
export function formatShares(value: number, signed = false): string {
  const abs = Math.abs(value);
  const text = abs >= 1e4 ? `${WHOLE.format(abs / 1e4)}만 주` : `${WHOLE.format(abs)}주`;
  const sign = value < 0 ? '−' : signed && value > 0 ? '+' : '';
  return `${sign}${text}`;
}

/** Percent change of a balance that moved by change to reach balance; null without a base. */
export function changeRate(balance: number, change: number | null): number | null {
  if (change === null) return null;
  const base = balance - change;
  return base > 0 ? (change / base) * 100 : null;
}
