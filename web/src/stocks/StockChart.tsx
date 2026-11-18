import { type PointerEvent, useState } from 'react';
import type { StockCandle, StockCurrency } from '../lib/model.ts';
import { candleGeometry, formatPrice } from '../lib/stocks.ts';

const WIDTH = 640;
const HEIGHT = 280;
const BOX = { width: WIDTH, height: HEIGHT, padLeft: 8, padRight: 64, padTop: 12, padBottom: 24 };
const VOLUME = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 0 });

/** Candle chart; hovering picks the nearest bar and shows its values above the chart. */
export function StockChart({ candles, currency }: { candles: StockCandle[]; currency: StockCurrency }) {
  const [hover, setHover] = useState<number | null>(null);
  const geometry = candleGeometry(candles, BOX);
  const first = candles[0];
  const last = candles[candles.length - 1];
  if (first === undefined || last === undefined) return null;
  const shownIndex = hover !== null && hover < candles.length ? hover : candles.length - 1;
  const shown = candles[shownIndex] ?? last;
  const price = (value: number) => formatPrice(value, currency);
  const labelX = WIDTH - BOX.padRight + 6;

  function onPointerMove(event: PointerEvent<SVGSVGElement>) {
    const rect = event.currentTarget.getBoundingClientRect();
    if (rect.width === 0) return;
    const x = (event.clientX - rect.left) / rect.width * WIDTH;
    let best = 0;
    geometry.bars.forEach((bar, index) => {
      if (Math.abs(bar.x - x) < Math.abs((geometry.bars[best]?.x ?? 0) - x)) best = index;
    });
    setHover(best);
  }

  return (
    <figure className="stocks-chart">
      <figcaption className="stocks-chart-info">
        {shown.date} 시 {price(shown.open)} 고 {price(shown.high)} 저 {price(shown.low)} 종 {price(shown.close)} 거래량{' '}
        {VOLUME.format(shown.volume)}
      </figcaption>
      <svg
        viewBox={`0 0 ${WIDTH} ${HEIGHT}`}
        width="100%"
        role="img"
        aria-label={`${first.date}부터 ${last.date}까지 가격 차트`}
        onPointerMove={onPointerMove}
        onPointerLeave={() => setHover(null)}
      >
        {geometry.bars.map((bar, index) => (
          <g key={candles[index]?.date ?? index} className={bar.up ? 'stock-up' : 'stock-down'}>
            <line x1={bar.x} x2={bar.x} y1={bar.wickTop} y2={bar.wickBottom} stroke="currentColor" />
            <rect
              x={bar.x - bar.width / 2}
              y={bar.bodyTop}
              width={bar.width}
              height={bar.bodyHeight}
              fill="currentColor"
              opacity={index === shownIndex ? 1 : .85}
            />
          </g>
        ))}
        <g className="stocks-chart-labels">
          <text x={labelX} y={geometry.yOf(geometry.max)} dominantBaseline="hanging">{price(geometry.max)}</text>
          <text x={labelX} y={geometry.yOf(geometry.min)}>{price(geometry.min)}</text>
          <text x={labelX} y={geometry.yOf(last.close)} dominantBaseline="middle" className="stocks-chart-last">
            {price(last.close)}
          </text>
          <text x={BOX.padLeft} y={HEIGHT - 6}>{first.date}</text>
          <text x={WIDTH - BOX.padRight} y={HEIGHT - 6} textAnchor="end">{last.date}</text>
        </g>
      </svg>
    </figure>
  );
}
