import { formatRate, toneOf } from '../lib/stocks.ts';

const ARROW = { up: '▲ ', down: '▼ ', flat: '' } as const;

/** "▲ 1,200원 (+1.99%)": arrow and color by direction; the amount only when a formatter is given. */
export function ArrowChange({ change, rate, format }: {
  change: number | null;
  rate: number | null;
  format?: (abs: number) => string;
}) {
  const tone = toneOf(rate ?? change);
  let text: string;
  if (change !== null && format !== undefined) {
    text = rate === null ? format(Math.abs(change)) : `${format(Math.abs(change))} (${formatRate(rate)})`;
  } else {
    text = formatRate(rate);
  }
  return <span className={`stock-${tone}`}>{text === '—' ? text : `${ARROW[tone]}${text}`}</span>;
}
