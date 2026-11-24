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
