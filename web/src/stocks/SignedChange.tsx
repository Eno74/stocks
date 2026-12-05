import { MINUS } from '../lib/format.ts';
import { formatRate, toneOf } from './stocks.ts';

/** "+1,800 +1.95%": always signed and colored by direction; the amount only when a formatter is given. */
export function SignedChange({ change, rate, format }: {
  change: number | null;
  rate: number | null;
  format?: (abs: number) => string;
}) {
  const tone = toneOf(rate ?? change);
  let text = formatRate(rate);
  if (change !== null && format !== undefined) {
    const abs = format(Math.abs(change));
    const amount = abs === format(0) ? abs : `${change > 0 ? '+' : MINUS}${abs}`;
    text = rate === null ? amount : `${amount} ${text}`;
  }
  return <span className={`stock-${tone}`}>{text}</span>;
}
