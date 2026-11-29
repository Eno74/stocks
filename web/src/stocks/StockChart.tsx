import { type PointerEvent, useEffect, useId, useMemo, useRef, useState } from 'react';
import type { DailyInterval, StockCandle, StockCurrency, StockDisclosureKind, StockInterval } from './model.ts';
import { barIndexOf, type ChartMark } from './disclosures.ts';
import { type ExpectedRange, quantilePrice } from './expectedRange.ts';
import { ichimoku, lastValue, movingAverage, volumeRatio } from './stockIndicators.ts';
import { candleGeometry, formatPrice, isMinuteInterval, spreadLabels, toneOf } from './stocks.ts';

/** A bar's dot takes the colour of its most telling filing: results, then periodic reports, and so on. */
const KIND_ORDER: Readonly<Record<StockDisclosureKind, number>> = { earnings: 0, periodic: 1, current: 2, ownership: 3, other: 4 };

export interface ChartShow {
  ma: boolean;
  cloud: boolean;
  volume: boolean;
}

export const MA_PERIODS = [5, 20, 60, 120] as const;

const AXIS_MIN = 56;
/** Upper bound of one 11px bold digit, so tags and grid labels never run out of the axis column. */
const LABEL_CHAR = 6.8;
const TAG_HEIGHT = 20;
const VOLUME_GAP = 6;
const VOLUME_HEIGHT = 64;
const DATES_HEIGHT = 18;
/** Share of the plot width kept on the right for the one-month range. */
const FUTURE_SHARE = 0.2;
/**
 * Central levels of the stacked cone bands, outermost first. Each band adds the same faint fill, so the
 * shade deepens toward the median and fades out past 95%; 50, 80 and 95% are the card's bands.
 */
const CONE_LEVELS = [0.98, 0.95, 0.9, 0.85, 0.8, 0.75, 0.7, 0.65, 0.6, 0.55, 0.5, 0.45, 0.4, 0.35, 0.3, 0.25, 0.2, 0.15, 0.1, 0.05] as const;
/** Points along each cone edge, enough for the square-root widening to look smooth. */
const CONE_STEPS = 16;
const VOLUME = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 0 });
const AXIS_KRW = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 0 });
const AXIS_USD = new Intl.NumberFormat('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 });
const UNIT: Readonly<Record<DailyInterval, string>> = { day: '일', week: '주', month: '개월' };

function axisPrice(value: number, currency: StockCurrency): string {
  return currency === 'KRW' ? AXIS_KRW.format(value) : AXIS_USD.format(value);
}

/** Axis column wide enough for the longest label plus the tag's 6px inset on both sides. */
function axisWidth(labels: readonly string[]): number {
  return Math.max(AXIS_MIN, Math.ceil(Math.max(...labels.map((label) => label.length)) * LABEL_CHAR) + 14);
}

/** About `count` round price levels between min and max. */
function niceTicks(min: number, max: number, count: number): number[] {
  const span = max - min;
  if (!(span > 0)) return [];
  const raw = span / count;
  const magnitude = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 2.5, 5, 10].map((m) => m * magnitude).find((s) => s >= raw) ?? 10 * magnitude;
  const ticks: number[] = [];
  for (let v = Math.ceil(min / step) * step; v <= max; v += step) ticks.push(Number(v.toPrecision(12)));
  return ticks;
}

function dateLabel(date: string, interval: StockInterval): string {
  const [y = '', m = '', d = ''] = date.split('-');
  return interval === 'month' ? `${y.slice(2)}.${m}` : `${Number(m)}.${d}`;
}

const pad2 = (n: number) => String(n).padStart(2, '0');

/** A daily bar's date, or a minute bar's local start time ("09:31", with "11.25 " over several days). */
function barLabel(candle: StockCandle, interval: StockInterval, withDate: boolean): string {
  if (candle.at === undefined) return dateLabel(candle.date, interval);
  const at = new Date(candle.at);
  const time = `${pad2(at.getHours())}:${pad2(at.getMinutes())}`;
  return withDate ? `${at.getMonth() + 1}.${pad2(at.getDate())} ${time}` : time;
}

/** Rendered width of an element, so the chart draws in real pixels and its text stays legible. */
function useWidth<T extends HTMLElement>(fallback: number) {
  const ref = useRef<T>(null);
  const [width, setWidth] = useState(fallback);
  useEffect(() => {
    const el = ref.current;
    if (el === null) return;
    const observer = new ResizeObserver(([entry]) => {
      const w = Math.round(entry?.contentRect.width ?? 0);
      if (w > 0) setWidth(w);
    });
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  return [ref, width] as const;
}

/**
 * Candles with optional moving averages, Ichimoku cloud and volume, plus a shaded one-month
 * range cone from the last close. `candles` is the whole series so averages exist from the first
 * visible bar; `bars` is how many of the latest are shown. Minute bars are labeled by their local time.
 * `marks` (filings) sit as dots under the bar they fall in, daily, weekly and monthly bars only;
 * `focus` is a date the crosshair points at while the pointer is away.
 */
export function StockChart({ candles, bars, interval, currency, range, show, marks, focus }: {
  candles: readonly StockCandle[];
  bars: number;
  interval: StockInterval;
  currency: StockCurrency;
  range: ExpectedRange | null;
  show: ChartShow;
  marks: readonly ChartMark[];
  focus: string | null;
}) {
  const [figureRef, width] = useWidth<HTMLElement>(640);
  const [hover, setHover] = useState<number | null>(null);
  const clipId = `stocks-clip-${useId().replace(/[^\w-]/g, '')}`;
  const averages = useMemo(() => MA_PERIODS.map((p) => movingAverage(candles, p)), [candles]);
  const cloud = useMemo(() => ichimoku(candles), [candles]);

  const start = Math.max(0, candles.length - bars);
  const visible = candles.slice(start);
  const first = visible[0];
  const last = visible[visible.length - 1];
  if (first === undefined || last === undefined) return null;

  // Filings of each visible bar, the most telling kind first.
  const barMarks = new Map<number, ChartMark[]>();
  const dates = visible.map((c) => c.date);
  if (!isMinuteInterval(interval)) {
    for (const mark of marks) {
      const index = barIndexOf(dates, mark.date);
      if (index >= 0) barMarks.set(index, [...(barMarks.get(index) ?? []), mark]);
    }
    for (const list of barMarks.values()) list.sort((a, b) => KIND_ORDER[a.kind] - KIND_ORDER[b.kind]);
  }
  const focusIndex = focus === null || isMinuteInterval(interval) ? -1 : barIndexOf(dates, focus);

  const priceHeight = width < 560 ? 240 : 360;
  const height = priceHeight + (show.volume ? VOLUME_GAP + VOLUME_HEIGHT : 0) + DATES_HEIGHT;
  const extremes = [last.close, ...visible.map((c) => c.high), ...visible.map((c) => c.low)];
  if (range !== null) extremes.push(range.high, range.low);
  const axis = axisWidth([Math.max(...extremes), Math.min(...extremes), last.close].map((v) => axisPrice(v, currency)));
  const plotRight = width - axis;
  const future = range === null ? 0 : Math.round(plotRight * FUTURE_SHARE);
  const geometry = candleGeometry(
    visible,
    { width, height: priceHeight, padLeft: 4, padRight: axis + future, padTop: 12, padBottom: barMarks.size > 0 ? 24 : 12 },
    { include: range === null ? [] : [range.low, range.high], padRatio: 0.04 },
  );
  const { yOf, step } = geometry;
  const xOf = (i: number) => geometry.bars[i]?.x ?? 0;
  const lastX = xOf(visible.length - 1);
  const futureLeft = lastX + step / 2;
  const ticks = niceTicks(geometry.min, geometry.max, priceHeight < 300 ? 3 : 5);
  const prevClose = visible[visible.length - 2]?.close ?? null;
  const lastTone = toneOf(prevClose === null ? null : last.close - prevClose);
  // The last close and the one-month range ends are tags in the axis column, spread so they never
  // touch; grid labels under any tag are dropped (their lines stay).
  const lastTag = { key: 'last', value: last.close, className: `is-${lastTone}` };
  const tags = range === null
    ? [lastTag]
    : [
      { key: 'high', value: range.high, className: 'is-range' },
      lastTag,
      { key: 'low', value: range.low, className: 'is-range' },
    ];
  const tagYs = spreadLabels(tags.map((tag) => yOf(tag.value)), TAG_HEIGHT + 2, TAG_HEIGHT / 2, priceHeight - TAG_HEIGHT / 2);
  const axisTicks = ticks.filter((tick) => tagYs.every((y) => Math.abs(yOf(tick) - y) >= 16));

  const shownIndex = hover !== null && hover < visible.length ? hover : focusIndex >= 0 ? focusIndex : visible.length - 1;
  const shownMarks = barMarks.get(shownIndex) ?? [];
  const shown = visible[shownIndex] ?? last;
  const price = (value: number) => formatPrice(value, currency);

  function line(series: readonly (number | null)[]): string {
    const points: string[] = [];
    for (let i = 0; i < visible.length; i++) {
      const v = series[start + i];
      if (v != null) points.push(`${xOf(i).toFixed(1)},${yOf(v).toFixed(1)}`);
    }
    return points.join(' ');
  }

  function cloudPolygon(): string {
    const upper: string[] = [];
    const lower: string[] = [];
    for (let i = 0; i < visible.length; i++) {
      const a = cloud.spanA[start + i];
      const b = cloud.spanB[start + i];
      if (a == null || b == null) continue;
      upper.push(`${xOf(i).toFixed(1)},${yOf(a).toFixed(1)}`);
      lower.unshift(`${xOf(i).toFixed(1)},${yOf(b).toFixed(1)}`);
    }
    return [...upper, ...lower].join(' ');
  }

  // The cone spreads with the square root of time from the last close to the horizon at the right edge.
  function coneEdge(r: ExpectedRange, p: number): string[] {
    const points: string[] = [];
    for (let k = 0; k <= CONE_STEPS; k++) {
      const x = lastX + ((plotRight - 6 - lastX) * k) / CONE_STEPS;
      points.push(`${x.toFixed(1)},${yOf(quantilePrice(r, p, k / CONE_STEPS)).toFixed(1)}`);
    }
    return points;
  }

  function onPointerMove(event: PointerEvent<SVGSVGElement>) {
    const rect = event.currentTarget.getBoundingClientRect();
    if (rect.width === 0) return;
    const x = (event.clientX - rect.left) / rect.width * width;
    let best = 0;
    geometry.bars.forEach((bar, index) => {
      if (Math.abs(bar.x - x) < Math.abs((geometry.bars[best]?.x ?? 0) - x)) best = index;
    });
    setHover(best);
  }

  const volumeTop = priceHeight + VOLUME_GAP;
  const maxVolume = Math.max(1, ...visible.map((c) => c.volume));
  // The newest minute bar is still forming (a live one starts at zero volume), so no ratio there.
  const ratio = isMinuteInterval(interval) ? null : volumeRatio(candles);
  const dateCount = width < 560 ? 3 : 5;
  const dateIndices = [
    ...new Set(Array.from({ length: dateCount }, (_, k) => Math.floor((k + 0.5) * visible.length / dateCount))),
  ];

  return (
    <figure className="stocks-chart" ref={figureRef}>
      <ul className="stocks-chart-legend" aria-label="범례">
        {show.ma && MA_PERIODS.map((period, i) => {
          const value = lastValue(averages[i] ?? []);
          return (
            <li key={period}>
              <span className={`stocks-legend-line stocks-ma-${period}`} aria-hidden="true" />
              MA{period} <strong>{value === null ? '—' : axisPrice(value, currency)}</strong>
            </li>
          );
        })}
        {show.cloud && (
          <li><span className="stocks-legend-box stocks-legend-cloud" aria-hidden="true" />구름대 · 기준선</li>
        )}
        {range !== null && (
          <li><span className="stocks-legend-box stocks-legend-cone" aria-hidden="true" />1개월 예상 범위 (짙을수록 가능성 높음 · 끝값 80%)</li>
        )}
        {barMarks.size > 0 && (
          <li><span className="stocks-legend-dot" aria-hidden="true" />공시 (점 색은 유형, 큰 점은 여러 건)</li>
        )}
      </ul>
      <figcaption className="stocks-chart-info">
        {barLabel(shown, interval, true)} 시 {price(shown.open)} 고 {price(shown.high)} 저 {price(shown.low)} 종 {price(shown.close)} 거래량{' '}
        {VOLUME.format(shown.volume)}
        {shownMarks[0] !== undefined && (
          <span className="stocks-chart-info-marks">
            {' '}· 공시 {shownMarks[0].title}{shownMarks.length > 1 ? ` 외 ${shownMarks.length - 1}건` : ''}
          </span>
        )}
      </figcaption>
      <svg
        viewBox={`0 0 ${width} ${height}`}
        width={width}
        height={height}
        role="img"
        aria-label={`${barLabel(first, interval, true)}부터 ${barLabel(last, interval, true)}까지 가격 차트`}
        onPointerMove={onPointerMove}
        onPointerLeave={() => setHover(null)}
      >
        <defs>
          <clipPath id={clipId}>
            <rect x={0} y={0} width={plotRight} height={priceHeight} />
          </clipPath>
        </defs>
        <rect className="stocks-chart-pane" x={0} y={0} width={plotRight} height={priceHeight} rx={12} />
        {ticks.map((tick) => (
          <line key={tick} className="stocks-chart-grid" x1={0} x2={plotRight} y1={yOf(tick)} y2={yOf(tick)} />
        ))}
        <g clipPath={`url(#${clipId})`}>
          {range !== null && (
            <>
              <rect className="stocks-chart-future" x={futureLeft} y={0} width={plotRight - futureLeft} height={priceHeight} />
              <line className="stocks-chart-future-edge" x1={futureLeft} x2={futureLeft} y1={0} y2={priceHeight} />
              <text className="stocks-chart-labels" x={futureLeft + 6} y={16}>{plotRight - futureLeft >= 80 ? '앞으로 1개월' : '1개월'}</text>
            </>
          )}
          {show.cloud && (
            <g className="stocks-chart-cloud">
              <polygon points={cloudPolygon()} />
              <polyline points={line(cloud.kijun)} />
            </g>
          )}
          {range !== null && (
            <g className="stocks-chart-cone">
              {CONE_LEVELS.map((level) => (
                <polygon key={level} points={[...coneEdge(range, (1 + level) / 2), ...coneEdge(range, (1 - level) / 2).reverse()].join(' ')} />
              ))}
              <polyline className="stocks-chart-cone-median" points={coneEdge(range, 0.5).join(' ')} />
            </g>
          )}
          {geometry.bars.map((bar, index) => (
            <g key={visible[index]?.at ?? visible[index]?.date ?? index} className={bar.up ? 'stock-up' : 'stock-down'}>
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
          {show.ma && MA_PERIODS.map((period, i) => (
            <polyline key={period} className={`stocks-chart-ma stocks-ma-${period}`} points={line(averages[i] ?? [])} />
          ))}
          {[...barMarks].map(([index, list]) => (
            <circle
              key={dates[index] ?? index}
              className={`stocks-chart-mark is-kind-${list[0]?.kind ?? 'other'}${index === focusIndex ? ' is-focused' : ''}`}
              cx={xOf(index)}
              cy={priceHeight - 9}
              r={list.length > 1 ? 4.5 : 3.5}
            />
          ))}
          {(hover !== null || focusIndex >= 0) && (
            <line className="stocks-chart-cross" x1={xOf(shownIndex)} x2={xOf(shownIndex)} y1={0} y2={priceHeight} />
          )}
        </g>
        <g className="stocks-chart-labels">
          {axisTicks.map((tick) => (
            <text key={tick} x={plotRight + 8} y={yOf(tick)} dominantBaseline="middle">{axisPrice(tick, currency)}</text>
          ))}
        </g>
        {tags.map((tag, i) => (
          <g key={tag.key} className={`stocks-chart-tag ${tag.className}`}>
            <rect x={plotRight + 2} y={(tagYs[i] ?? 0) - TAG_HEIGHT / 2} width={axis - 4} height={TAG_HEIGHT} rx={6} />
            <text x={plotRight + 8} y={tagYs[i]} dominantBaseline="middle">{axisPrice(tag.value, currency)}</text>
          </g>
        ))}
        {show.volume && (
          <g>
            <rect className="stocks-chart-pane" x={0} y={volumeTop} width={plotRight} height={VOLUME_HEIGHT} rx={10} />
            {geometry.bars.map((bar, index) => {
              const h = (visible[index]?.volume ?? 0) / maxVolume * (VOLUME_HEIGHT - 18);
              return (
                <rect
                  key={visible[index]?.at ?? visible[index]?.date ?? index}
                  className={`stocks-chart-volume ${bar.up ? 'stock-up' : 'stock-down'}`}
                  x={bar.x - bar.width / 2}
                  y={volumeTop + VOLUME_HEIGHT - h}
                  width={bar.width}
                  height={h}
                  fill="currentColor"
                />
              );
            })}
            <text className="stocks-chart-labels" x={8} y={volumeTop + 13}>
              거래량{ratio === null || isMinuteInterval(interval) ? '' : ` · 20${UNIT[interval]} 평균 대비 ${Math.round(ratio)}%`}
            </text>
          </g>
        )}
        <g className="stocks-chart-labels">
          {dateIndices.map((i) => {
            const candle = visible[i];
            return (
              <text key={i} x={xOf(i)} y={height - 4} textAnchor="middle">
                {candle === undefined ? '' : barLabel(candle, interval, first.date !== last.date)}
              </text>
            );
          })}
        </g>
      </svg>
    </figure>
  );
}
