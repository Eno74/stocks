import { type CSSProperties, type FocusEvent, type KeyboardEvent, type PointerEvent, useEffect, useId, useMemo, useRef, useState } from 'react';
import type { TradingFill } from '../lib/model.ts';
import type { DailyInterval, StockCandle, StockCurrency, StockDisclosure, StockInterval } from './model.ts';
import { barLabel, crossLabel, thinTicks, timeTicks } from './chartTime.ts';
import { barIndexOf, disclosureKindLabel, disclosureWhen, markLetter, marksByBar } from './disclosures.ts';
import { type ExpectedRange, quantilePrice } from './expectedRange.ts';
import { ichimoku, movingAverage, rsi, volumeRatio } from './stockIndicators.ts';
import { candleGeometry, isMinuteInterval, spreadLabels, toneOf } from './stocks.ts';
import { BOOK_NAME, fillReason, fillText, SIDE_NAME, TRADE_PATH, type TradeMark, tradeMarks } from './tradeMarks.ts';
import { Change } from '../ui/Figure.tsx';

/** Overlays and lower panes the chart draws. */
export interface ChartShow {
  ma: boolean;
  cloud: boolean;
  volume: boolean;
  rsi: boolean;
}

export const MA_PERIODS = [5, 20, 60, 120] as const;
const RSI_PERIOD = 14;
const VOLUME_PERIOD = 20;

const AXIS_MIN = 60;
/** Upper bound of one 11px bold digit, so tags and grid labels never run out of the axis column. */
const LABEL_CHAR = 6.8;
const TAG_HEIGHT = 20;
/** Room over the candles for the legend's two lines when it sits on the price pane. */
const LEGEND_ROOM = 50;
/** Row at the foot of the price pane for the filing marks. */
const MARK_ROW = 24;
const MARK_SIZE = 18;
/** A fill mark (▲ buy under the bar's low, ▼ sell over its high), the gap between stacked ones and to the bar. */
const TRADE_SIZE = 16;
const TRADE_GAP = 2;
const TRADE_OFFSET = 3;
const TRADE_TIP_WIDTH = 300;
/** Fills a bar's tooltip lists before it counts the rest. */
const TRADE_TIP_FILLS = 4;
const PANE_GAP = 10;
const VOLUME_HEIGHT = 56;
const RSI_HEIGHT = 60;
const DATES_HEIGHT = 26;
/** Below this width the legend moves over the chart instead of onto it. */
const WIDE = 560;
/** Least space between two time labels. */
const TICK_GAP = 56;
const TIP_WIDTH = 248;
/** A tooltip opened by hovering stays while the pointer is this close to its bar, so it can reach the links. */
const TIP_REACH = 28;
/** Share of the plot width kept on the right for the one-month range. */
const FUTURE_SHARE = 0.2;
/**
 * Central levels of the stacked cone bands, outermost first. Each band adds the same faint fill, so the
 * shade deepens toward the median and fades out past 95%; 50, 80 and 95% are the card's bands.
 */
const CONE_LEVELS = [0.98, 0.95, 0.9, 0.85, 0.8, 0.75, 0.7, 0.65, 0.6, 0.55, 0.5, 0.45, 0.4, 0.35, 0.3, 0.25, 0.2, 0.15, 0.1, 0.05] as const;
/** Points along each cone edge, enough for the square-root widening to look smooth. */
const CONE_STEPS = 16;
const AXIS_KRW = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 0 });
const AXIS_USD = new Intl.NumberFormat('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 });
const COUNT = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 0 });
const SHORT = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 1 });
const UNIT: Readonly<Record<DailyInterval, string>> = { day: '일', week: '주', month: '개월' };
/** What one bar is, for the tooltip: 그날 종가, 그 주 종가. */
const BAR_WORD: Readonly<Record<DailyInterval, string>> = { day: '그날', week: '그 주', month: '그 달' };
const INTERVAL_NAME: Readonly<Record<StockInterval, string>> = {
  '1m': '1분봉',
  '5m': '5분봉',
  '15m': '15분봉',
  day: '일봉',
  week: '주봉',
  month: '월봉',
};

function axisPrice(value: number, currency: StockCurrency): string {
  return currency === 'KRW' ? AXIS_KRW.format(value) : AXIS_USD.format(value);
}

/** Shares in Korean units: 612,000 is 61.2만, 120,000,000 is 1.2억. */
function shortCount(value: number): string {
  if (value >= 1e8) return `${SHORT.format(value / 1e8)}억`;
  if (value >= 1e4) return `${SHORT.format(value / 1e4)}만`;
  return COUNT.format(value);
}

/** A volume against its average: 2.4배 from one and a half times the average up, 35% below it. */
function ratioText(percent: number): string {
  return percent >= 150 ? `${SHORT.format(percent / 100)}배` : `${Math.round(percent)}%`;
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
 * Candles with moving averages, the Ichimoku cloud and a shaded one-month range cone from the last close,
 * over volume and RSI panes on the same time axis. `candles` is the whole series so averages exist from the
 * first visible bar; `bars` is how many of the latest are shown. The legend over the pane reads the bar
 * under the pointer. Filings (`marks`, day, week and month bars only) sit as lettered marks at the foot of
 * the price pane; hovering or pressing one opens a tooltip with the bar's move and a link to the filings
 * (`filingsHref`, `onOpenFilings` gets the bar's date). `focus` is a date the crosshair points at while the
 * pointer is away; `reference` is the close the last price is compared with (a dashed line).
 */
export function StockChart({
  name,
  candles,
  bars,
  interval,
  currency,
  range,
  show,
  marks,
  fills,
  focus,
  reference,
  large,
  filingsHref,
  onOpenFilings,
}: {
  name: string;
  candles: readonly StockCandle[];
  bars: number;
  interval: StockInterval;
  currency: StockCurrency;
  range: ExpectedRange | null;
  show: ChartShow;
  marks: readonly StockDisclosure[];
  /** The paper books' fills of the symbol to mark, any order. */
  fills: readonly TradingFill[];
  focus: string | null;
  reference: number | null;
  large: boolean;
  filingsHref: string;
  onOpenFilings: (date: string) => void;
}) {
  const [canvasRef, width] = useWidth<HTMLDivElement>(720);
  const [hover, setHover] = useState<number | null>(null);
  // The bar (by date, so a refresh keeps it) whose filings or fills the tooltip shows; a pressed mark
  // pins it, and only a pressed fill mark opens the fills.
  const [tip, setTip] = useState<{ date: string; pinned: boolean; kind: 'filing' | 'trade' } | null>(null);
  const clipId = `stocks-clip-${useId().replace(/[^\w-]/g, '')}`;
  const averages = useMemo(() => MA_PERIODS.map((p) => movingAverage(candles, p)), [candles]);
  const cloud = useMemo(() => ichimoku(candles), [candles]);
  const strength = useMemo(() => rsi(candles, RSI_PERIOD), [candles]);

  const start = Math.max(0, candles.length - bars);
  const visible = candles.slice(start);
  const first = visible[0];
  const last = visible[visible.length - 1];
  if (first === undefined || last === undefined) return null;

  const minute = isMinuteInterval(interval);
  const dates = visible.map((c) => c.date);
  const barMarks = minute ? new Map<number, StockDisclosure[]>() : marksByBar(dates, marks);
  const barTrades = minute ? new Map<number, TradeMark[]>() : tradeMarks(dates, fills);
  const focusIndex = focus === null || minute ? -1 : barIndexOf(dates, focus);
  // Room over the highest bar and under the lowest for the most fill marks any bar stacks.
  let sellStack = 0;
  let buyStack = 0;
  for (const list of barTrades.values()) {
    sellStack = Math.max(sellStack, list.filter((m) => m.side === 'sell').length);
    buyStack = Math.max(buyStack, list.filter((m) => m.side === 'buy').length);
  }
  const stackRoom = (n: number) => (n === 0 ? 0 : TRADE_OFFSET + n * (TRADE_SIZE + TRADE_GAP));

  const wide = width >= WIDE;
  const priceHeight = large ? 560 : wide ? 340 : 240;
  const padTop = (wide ? LEGEND_ROOM : 10) + stackRoom(sellStack);
  const padBottom = (barMarks.size > 0 ? MARK_ROW + 6 : 10) + stackRoom(buyStack);
  const volumeTop = priceHeight + PANE_GAP;
  const rsiTop = (show.volume ? volumeTop + VOLUME_HEIGHT : priceHeight) + PANE_GAP;
  const panesBottom = show.rsi ? rsiTop + RSI_HEIGHT : show.volume ? volumeTop + VOLUME_HEIGHT : priceHeight;
  const height = panesBottom + DATES_HEIGHT;

  const extremes = [last.close, ...visible.map((c) => c.high), ...visible.map((c) => c.low)];
  const include = range === null ? [] : [range.low, range.high];
  if (reference !== null) include.push(reference);
  extremes.push(...include);
  const axis = axisWidth([Math.max(...extremes), Math.min(...extremes), last.close].map((v) => axisPrice(v, currency)));
  const plotRight = width - axis;
  const future = range === null ? 0 : Math.round(plotRight * FUTURE_SHARE);
  const geometry = candleGeometry(
    visible,
    { width, height: priceHeight, padLeft: 4, padRight: axis + future, padTop, padBottom },
    { include, padRatio: 0.04 },
  );
  const { yOf, step } = geometry;
  const xOf = (i: number) => geometry.bars[i]?.x ?? 0;
  const lastX = xOf(visible.length - 1);
  const futureLeft = lastX + step / 2;
  const ticks = niceTicks(geometry.min, geometry.max, priceHeight < 300 ? 3 : large ? 8 : 5);
  const lastTone = toneOf(reference === null ? null : last.close - reference);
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

  const tipIndex = tip !== null
    ? barIndexOf(dates, tip.date)
    : hover === null && barMarks.has(focusIndex) ? focusIndex : -1;
  const filingTip = tip === null || tip.kind === 'filing';
  const tipMarks = filingTip ? barMarks.get(tipIndex) ?? [] : [];
  const tipTrades = filingTip ? [] : barTrades.get(tipIndex) ?? [];
  const hoverIndex = hover !== null && hover < visible.length ? hover : null;
  const shownIndex = hoverIndex ?? (tipIndex >= 0 ? tipIndex : focusIndex >= 0 ? focusIndex : visible.length - 1);
  const crosshair = hoverIndex !== null || tipIndex >= 0 || focusIndex >= 0;
  const shown = visible[shownIndex] ?? last;
  const shownBefore = candles[start + shownIndex - 1]?.close ?? null;
  const severalDays = first.date !== last.date;

  function line(series: readonly (number | null)[], y: (v: number) => number): string {
    const points: string[] = [];
    for (let i = 0; i < visible.length; i++) {
      const v = series[start + i];
      if (v != null) points.push(`${xOf(i).toFixed(1)},${y(v).toFixed(1)}`);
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
    if (rect.width === 0 || step === 0) return;
    const x = (event.clientX - rect.left) / rect.width * width;
    const index = Math.min(visible.length - 1, Math.max(0, Math.round((x - 4) / step - 0.5)));
    setHover(index);
    if (tip?.pinned) return;
    const date = visible[index]?.date;
    if (date !== undefined && barMarks.has(index)) setTip({ date, pinned: false, kind: 'filing' });
    else if (tip !== null && Math.abs(xOf(index) - xOf(tipIndex)) > TIP_REACH) setTip(null);
  }

  function onPointerLeave() {
    setHover(null);
    if (!tip?.pinned) setTip(null);
  }

  // A pinned tooltip closes when focus leaves the chart (a press elsewhere) or on Escape.
  function onBlur(event: FocusEvent<HTMLDivElement>) {
    if (tip !== null && !event.currentTarget.contains(event.relatedTarget)) setTip(null);
  }

  function onKeyDown(event: KeyboardEvent<HTMLDivElement>) {
    if (event.key === 'Escape' && tip !== null) setTip(null);
  }

  const shownVolumeRatio = minute ? null : volumeRatio(candles.slice(0, start + shownIndex + 1), VOLUME_PERIOD);
  const shownRsi = strength[start + shownIndex] ?? null;
  const rsiY = (v: number) => rsiTop + RSI_HEIGHT - v / 100 * RSI_HEIGHT;
  const maxVolume = Math.max(1, ...visible.map((c) => c.volume));
  const crossX = xOf(shownIndex);
  const crossText = crossLabel(shown, interval, severalDays);
  const crossWidth = crossText.length * 7 + 14;
  const crossLeft = Math.min(Math.max(crossX - crossWidth / 2, 0), plotRight - crossWidth);
  // Boundary lines sit between bars; a label is dropped where it would run under the crosshair's date tag.
  const timeMarks = thinTicks(timeTicks(visible, interval), xOf, TICK_GAP)
    .map((tick) => ({ ...tick, x: xOf(tick.index) - step / 2 }))
    .filter((tick) => tick.x > 0);

  const tipX = xOf(tipIndex);
  const tipNode = tipMarks[0] === undefined ? null : (
    <FilingTip
      key="tip"
      marks={tipMarks}
      left={tipX - TIP_WIDTH - 12 >= 0 ? tipX - TIP_WIDTH - 12 : tipX + 12}
      top={padTop + 4}
      bar={visible[tipIndex] ?? last}
      before={candles[start + tipIndex - 1]?.close ?? null}
      ratio={volumeRatio(candles.slice(0, start + tipIndex + 1), VOLUME_PERIOD)}
      interval={interval}
      filingsHref={filingsHref}
      onOpen={() => onOpenFilings(visible[tipIndex]?.date ?? last.date)}
    />
  );
  const tradeTipNode = tipTrades.length === 0 ? null : (
    <TradeTip
      key="trade-tip"
      marks={tipTrades}
      label={crossLabel(visible[tipIndex] ?? last, interval, false)}
      left={tipX - TRADE_TIP_WIDTH - 12 >= 0 ? tipX - TRADE_TIP_WIDTH - 12 : tipX + 12}
      top={padTop + 4}
    />
  );

  return (
    <figure className="stocks-chart">
      {/* biome-ignore lint/a11y/noStaticElementInteractions: Escape and leaving focus only close the tooltip the marks opened */}
      <div className="stocks-chart-canvas" ref={canvasRef} onPointerLeave={onPointerLeave} onBlur={onBlur} onKeyDown={onKeyDown}>
        <figcaption
          className={wide ? 'stocks-chart-legend is-over' : 'stocks-chart-legend'}
          style={wide ? { right: axis + future + 8 } : undefined}
        >
          <span className="stocks-chart-ohlc">
            <b>{name} {INTERVAL_NAME[interval]}</b>
            {minute && <span>{barLabel(shown, interval, severalDays)}</span>}
            <span>시 <span className="num">{axisPrice(shown.open, currency)}</span></span>
            <span>고 <span className="num">{axisPrice(shown.high, currency)}</span></span>
            <span>저 <span className="num">{axisPrice(shown.low, currency)}</span></span>
            <span>종 <span className="num">{axisPrice(shown.close, currency)}</span></span>
            <Change value={shownBefore === null || shownBefore === 0 ? null : (shown.close / shownBefore - 1) * 100} />
          </span>
          <span className="stocks-chart-lines">
            {show.ma && MA_PERIODS.map((period, i) => {
              const value = averages[i]?.[start + shownIndex] ?? null;
              return (
                <span key={period} className={`stocks-ma-${period}`}>
                  <i className="stocks-legend-line" aria-hidden="true" />
                  {period}{minute ? '봉' : UNIT[interval as DailyInterval]}
                  <span className="num">{value === null ? '—' : axisPrice(value, currency)}</span>
                </span>
              );
            })}
            {show.cloud && <span><i className="stocks-legend-box stocks-legend-cloud" aria-hidden="true" />일목 구름대·기준선</span>}
          </span>
        </figcaption>
        {/* The svg's own box: the marks and the tooltip are placed in its pixels. */}
        <div className="stocks-chart-plot">
          <svg
            viewBox={`0 0 ${width} ${height}`}
            width={width}
            height={height}
            role="img"
            aria-label={`${name} ${INTERVAL_NAME[interval]} ${barLabel(first, interval, true)}부터 ${barLabel(last, interval, true)}까지${show.volume ? ', 거래량' : ''}${show.rsi ? ', RSI' : ''}`}
            onPointerMove={onPointerMove}
          >
            <defs>
              <clipPath id={clipId}>
                <rect x={0} y={0} width={plotRight} height={priceHeight} />
              </clipPath>
            </defs>
            {timeMarks.map((tick) => (
              <line key={tick.index} className="stocks-chart-grid" x1={tick.x} x2={tick.x} y1={0} y2={panesBottom} />
            ))}
            {ticks.map((tick) => (
              <line key={tick} className="stocks-chart-grid" x1={0} x2={plotRight} y1={yOf(tick)} y2={yOf(tick)} />
            ))}
            <g clipPath={`url(#${clipId})`}>
              {range !== null && (
                <>
                  <rect className="stocks-chart-future" x={futureLeft} y={0} width={plotRight - futureLeft} height={priceHeight} />
                  <line className="stocks-chart-future-edge" x1={futureLeft} x2={futureLeft} y1={0} y2={priceHeight} />
                  <text className="stocks-chart-labels" x={futureLeft + 6} y={padTop + 4}>{plotRight - futureLeft >= 80 ? '앞으로 1개월' : '1개월'}</text>
                </>
              )}
              {reference !== null && (
                <line className="stocks-chart-reference" x1={0} x2={plotRight} y1={yOf(reference)} y2={yOf(reference)} />
              )}
              {show.cloud && (
                <g className="stocks-chart-cloud">
                  <polygon points={cloudPolygon()} />
                  <polyline points={line(cloud.kijun, yOf)} />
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
                  <rect x={bar.x - bar.width / 2} y={bar.bodyTop} width={bar.width} height={bar.bodyHeight} fill="currentColor" />
                </g>
              ))}
              {show.ma && MA_PERIODS.map((period, i) => (
                <polyline key={period} className={`stocks-chart-ma stocks-ma-${period}`} points={line(averages[i] ?? [], yOf)} />
              ))}
              <line className={`stocks-chart-last is-${lastTone}`} x1={0} x2={plotRight} y1={yOf(last.close)} y2={yOf(last.close)} />
            </g>
            <line className="stocks-chart-rule" x1={0} x2={plotRight} y1={priceHeight} y2={priceHeight} />
            <g className="stocks-chart-labels">
              {axisTicks.map((tick) => (
                <text key={tick} x={plotRight + 8} y={yOf(tick)} dominantBaseline="middle">{axisPrice(tick, currency)}</text>
              ))}
            </g>
            {tags.map((tag, i) => (
              <g key={tag.key} className={`stocks-chart-tag ${tag.className}`}>
                <rect x={plotRight + 2} y={(tagYs[i] ?? 0) - TAG_HEIGHT / 2} width={axis - 4} height={TAG_HEIGHT} rx={2} />
                <text x={plotRight + 8} y={tagYs[i]} dominantBaseline="middle">{axisPrice(tag.value, currency)}</text>
              </g>
            ))}
            {show.volume && (
              <g>
                {geometry.bars.map((bar, index) => {
                  const h = (visible[index]?.volume ?? 0) / maxVolume * (VOLUME_HEIGHT - 16);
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
                <line className="stocks-chart-rule" x1={0} x2={plotRight} y1={volumeTop + VOLUME_HEIGHT} y2={volumeTop + VOLUME_HEIGHT} />
                <text className="stocks-chart-labels" x={6} y={volumeTop + 11}>
                  거래량{shownVolumeRatio === null ? '' : ` · ${VOLUME_PERIOD}${UNIT[interval as DailyInterval]} 평균 대비 ${ratioText(shownVolumeRatio)}`}
                </text>
                <text className="stocks-chart-labels" x={plotRight + 8} y={volumeTop + 11}>거래량</text>
                <text className="stocks-chart-labels is-value" x={plotRight + 8} y={volumeTop + 27}>{shortCount(shown.volume)}</text>
              </g>
            )}
            {show.rsi && (
              <g>
                <rect className="stocks-chart-band" x={0} y={rsiY(70)} width={plotRight} height={rsiY(30) - rsiY(70)} />
                <line className="stocks-chart-rule" x1={0} x2={plotRight} y1={rsiTop + RSI_HEIGHT} y2={rsiTop + RSI_HEIGHT} />
                <polyline className="stocks-chart-rsi" points={line(strength, rsiY)} />
                <text className="stocks-chart-labels" x={6} y={rsiTop + 10}>
                  RSI {RSI_PERIOD} <tspan className="is-value">{shownRsi === null ? '—' : shownRsi.toFixed(1)}</tspan>
                </text>
                <text className="stocks-chart-labels" x={plotRight + 8} y={rsiY(70)} dominantBaseline="middle">70</text>
                <text className="stocks-chart-labels" x={plotRight + 8} y={rsiY(30)} dominantBaseline="middle">30</text>
              </g>
            )}
            {crosshair && <line className="stocks-chart-cross" x1={crossX} x2={crossX} y1={0} y2={panesBottom} />}
            <g className="stocks-chart-labels">
              {timeMarks
                .filter((tick) => tick.x + 40 < plotRight && (tick.x + 40 < crossLeft || tick.x + 4 > crossLeft + crossWidth))
                .map((tick) => (
                  <text key={tick.index} className={tick.major ? 'is-value' : undefined} x={tick.x + 4} y={height - 8}>{tick.label}</text>
                ))}
            </g>
            <g className="stocks-chart-date">
              <rect x={crossLeft} y={panesBottom + 4} width={crossWidth} height={18} rx={2} />
              <text x={crossLeft + crossWidth / 2} y={panesBottom + 13} textAnchor="middle" dominantBaseline="middle">{crossText}</text>
            </g>
          </svg>
          {[...barMarks].map(([index, list]) => {
            const date = visible[index]?.date ?? '';
            const lead = list[0];
            if (lead === undefined) return null;
            const open = filingTip && index === tipIndex;
            return [
              <button
                key={date}
                type="button"
                className={`stocks-chart-mark is-kind-${lead.kind}${list.length > 1 ? ' is-many' : ''}${open ? ' is-open' : ''}`}
                style={{ left: xOf(index) - MARK_SIZE / 2, top: priceHeight - MARK_ROW + (MARK_ROW - MARK_SIZE) / 2 }}
                aria-expanded={open}
                aria-label={`${crossLabel(visible[index] ?? last, interval, false)} ${list.length > 1 ? `공시 ${list.length}건` : disclosureKindLabel(lead.kind)}: ${lead.title}`}
                onPointerEnter={() => { if (!tip?.pinned) setTip({ date, pinned: false, kind: 'filing' }); }}
                onClick={() => setTip((current) => (current?.pinned && current.kind === 'filing' && current.date === date
                  ? null
                  : { date, pinned: true, kind: 'filing' }))}
              >
                {markLetter(lead.kind)}
              </button>,
              open ? tipNode : null,
            ];
          })}
          {[...barTrades].map(([index, list]) => {
            const candle = visible[index];
            if (candle === undefined) return null;
            const date = candle.date;
            const open = !filingTip && index === tipIndex;
            const toggle = () => setTip((current) => (current?.kind === 'trade' && current.date === date
              ? null
              : { date, pinned: true, kind: 'trade' }));
            let buys = 0;
            let sells = 0;
            return [
              ...list.map((mark) => {
                const stack = mark.side === 'buy' ? buys++ : sells++;
                const top = mark.side === 'buy'
                  ? yOf(candle.low) + TRADE_OFFSET + stack * (TRADE_SIZE + TRADE_GAP)
                  : yOf(candle.high) - TRADE_OFFSET - TRADE_SIZE - stack * (TRADE_SIZE + TRADE_GAP);
                return (
                  <button
                    key={`${date}-${mark.side}-${mark.book}`}
                    type="button"
                    className={`stocks-trade-mark is-${mark.side} is-book-${mark.book.toLowerCase()}${open ? ' is-open' : ''}`}
                    style={{ left: xOf(index) - TRADE_SIZE / 2, top }}
                    aria-expanded={open}
                    aria-label={`${crossLabel(candle, interval, false)} ${BOOK_NAME[mark.book]} ${SIDE_NAME[mark.side]} ${mark.fills.length}건, 판단 근거 보기`}
                    onClick={toggle}
                  >
                    <svg viewBox="0 0 16 16" aria-hidden="true"><path d={TRADE_PATH[mark.side]} /></svg>
                    {mark.fills.length > 1 && <span className="stocks-trade-count" aria-hidden="true">{mark.fills.length}</span>}
                  </button>
                );
              }),
              open ? tradeTipNode : null,
            ];
          })}
        </div>
      </div>
    </figure>
  );
}

/**
 * The paper books' fills of one bar, in the order they filled: the book, side, shares and average price, the sleeve and
 * the rule that made the order, the values it judged by and what held it back or cut it.
 */
function TradeTip({ marks, label, left, top }: { marks: readonly TradeMark[]; label: string; left: number; top: number }) {
  const fills = marks.flatMap((m) => m.fills).sort((a, b) => a.at.localeCompare(b.at));
  return (
    <div
      className="stocks-chart-tip stocks-trade-tip"
      style={{ '--tip-left': `${left}px`, '--tip-top': `${top}px`, '--tip-width': `${TRADE_TIP_WIDTH}px` } as CSSProperties}
    >
      <p className="stocks-chart-tip-when">{label} 체결 {fills.length}건</p>
      <ol className="stocks-trade-list">
        {fills.slice(0, TRADE_TIP_FILLS).map((fill) => {
          const reason = fillReason(fill);
          return (
            <li key={`${fill.book}-${fill.intent.id}`} className="stocks-trade-item">
              <p className="stocks-trade-head">
                <svg className={`stocks-trade-key is-${fill.intent.side} is-book-${fill.book.toLowerCase()}`} viewBox="0 0 16 16" aria-hidden="true">
                  <path d={TRADE_PATH[fill.intent.side]} />
                </svg>
                <b>{BOOK_NAME[fill.book]}</b> <span className="num">{fillText(fill)}</span>
              </p>
              <p className="stocks-trade-rule"><span className="stocks-trade-sleeve">{reason.sleeve}</span> {reason.rule}</p>
              {reason.facts.length > 0 && (
                <ul className="stocks-trade-facts">{reason.facts.map((text) => <li key={text}>{text}</li>)}</ul>
              )}
              {reason.blocked.length > 0 && (
                <>
                  <p className="stocks-trade-blocked-title">막은 것·줄인 것</p>
                  <ul className="stocks-trade-blocked">{reason.blocked.map((text) => <li key={text}>{text}</li>)}</ul>
                </>
              )}
            </li>
          );
        })}
      </ol>
      {fills.length > TRADE_TIP_FILLS && <p className="stocks-chart-tip-more">외 {fills.length - TRADE_TIP_FILLS}건</p>}
    </div>
  );
}

/** The filings of one bar with the bar's close and volume, and the way to the filings list. */
function FilingTip({ marks, left, top, bar, before, ratio, interval, filingsHref, onOpen }: {
  marks: readonly StockDisclosure[];
  left: number;
  top: number;
  bar: StockCandle;
  before: number | null;
  ratio: number | null;
  interval: StockInterval;
  filingsHref: string;
  onOpen: () => void;
}) {
  const lead = marks[0];
  if (lead === undefined) return null;
  const daily = isMinuteInterval(interval) ? 'day' : interval;
  const url = marks.find((m) => m.url !== null)?.url ?? null;
  return (
    <div className="stocks-chart-tip" style={{ '--tip-left': `${left}px`, '--tip-top': `${top}px`, '--tip-width': `${TIP_WIDTH}px` } as CSSProperties}>
      <p className="stocks-chart-tip-when">{disclosureWhen(lead)} {disclosureKindLabel(lead.kind)}</p>
      <ul>
        {marks.slice(0, 3).map((m) => <li key={m.id}>{m.title}</li>)}
      </ul>
      {marks.length > 3 && <p className="stocks-chart-tip-more">외 {marks.length - 3}건</p>}
      <p>
        {BAR_WORD[daily]} 종가{' '}
        <Change value={before === null || before === 0 ? null : (bar.close / before - 1) * 100} />
        {ratio !== null && `, 거래량 ${VOLUME_PERIOD}${UNIT[daily]} 평균 대비 ${ratioText(ratio)}`}
      </p>
      <p className="stocks-chart-tip-links">
        <a href={filingsHref} onClick={onOpen}>공시 읽기</a>
        {url !== null && <a href={url} target="_blank" rel="noopener noreferrer">원문</a>}
      </p>
    </div>
  );
}
