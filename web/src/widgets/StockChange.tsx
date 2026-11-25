import { type ReactNode, useEffect, useRef, useState } from 'react';
import type { StockCurrency } from '../stocks/model.ts';
import { formatRate, formatSignedPrice, toneOf } from '../stocks/stocks.ts';

/** Price change colored by Korean convention; the amount is shown only when a currency is given. */
export function StockChange({ change, rate, currency }: { change: number | null; rate: number | null; currency?: StockCurrency }) {
  return (
    <span className={`stock-${toneOf(rate ?? change)}`}>
      {currency === undefined ? formatRate(rate) : `${formatSignedPrice(change, currency)} ${formatRate(rate)}`}
    </span>
  );
}

/** Price text that flashes in the up or down color for a moment when `value` moves. */
export function FlashPrice({ value, children }: { value: number | null; children: ReactNode }) {
  const previous = useRef(value);
  const [flash, setFlash] = useState<{ up: boolean; count: number } | null>(null);
  useEffect(() => {
    const before = previous.current;
    previous.current = value;
    if (before === null || value === null || before === value) return;
    setFlash((current) => ({ up: value > before, count: (current?.count ?? 0) + 1 }));
  }, [value]);
  // A new key restarts the animation on every move.
  return (
    <span key={flash?.count ?? 0} className={flash === null ? undefined : `stock-flash ${flash.up ? 'is-up' : 'is-down'}`}>
      {children}
    </span>
  );
}

/** How a price is updated ('실시간', 'N분 지연', '10초 간격'); nothing for null. */
export function LiveLabel({ label }: { label: string | null }) {
  if (label === null) return null;
  return <span className={`stock-live${label === '실시간' ? ' is-live' : ''}`}>{label}</span>;
}
