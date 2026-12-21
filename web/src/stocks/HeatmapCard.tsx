import { type CSSProperties, type ReactNode, useState } from 'react';
import { caches } from '../lib/cache.ts';
import { MINUS, stockLabel } from '../lib/format.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus } from '../ui/CacheStatus.tsx';
import { Card, CardState } from '../ui/Card.tsx';
import {
  HEAT_FULL,
  HEAT_STRONG,
  HEATMAP_PERIOD_LABELS,
  HEATMAP_PERIODS,
  type HeatmapPeriod,
  type HeatTile,
  heatShade,
  heatSummary,
  heatTiles,
  heatWeights,
  treemap,
} from './heatmap.ts';
import { useLive, withLiveTick } from './live.ts';
import { useUsdKrw } from './MarketWeather.tsx';
import type { ReturnsState } from './ReturnsCard.tsx';
import { formatRate, toneOf } from './stocks.ts';

/** The treemap's box is this many times as wide as tall (styles: .heat-box aspect-ratio). */
const ASPECT = 8 / 3;

/**
 * 관심 종목 히트맵 of the stocks home: a squarified treemap with one tile per watchlist symbol, its area
 * the market cap (dollar caps at the won-dollar rate) and its colour the move. The day reads the cached
 * quotes (and any live ticks already streaming), the week and month the returns the page fetched for the
 * period-returns card, the sizes the watchlist figures the rail reads too.
 */
export function HeatmapCard({ returns, selected, onOpen }: {
  returns: ReturnsState | null;
  selected: string | null;
  onOpen(symbol: string): void;
}) {
  const [period, setPeriod] = useState<HeatmapPeriod>('1d');
  const watchlist = useCached(caches.stocksWatchlist);
  const quotes = useCached(caches.stocksQuotes);
  const figures = useCached(caches.stocksFigures);
  const fx = useUsdKrw();
  const live = useLive();
  const symbols = watchlist.data;
  const colour = period === '1d' ? '전일 대비' : `${HEATMAP_PERIOD_LABELS[period]} 등락`;

  let body: ReactNode;
  let sized = true;
  if (symbols === null) {
    body = <CardState kind={watchlist.error === null ? 'loading' : 'error'}>{watchlist.error?.message ?? '관심 종목을 불러오는 중입니다…'}</CardState>;
  } else if (symbols.length === 0) {
    body = <CardState kind="empty">관심 종목이 없습니다. 관심 종목 목록의 검색창에서 종목을 추가하세요.</CardState>;
  } else if (period !== '1d' && returns === null) {
    body = <CardState kind="loading">기간 수익률을 계산하는 중입니다…</CardState>;
  } else if (period !== '1d' && returns !== null && 'error' in returns) {
    body = <CardState kind="error">{returns.error}</CardState>;
  } else {
    const rows = returns !== null && 'rows' in returns ? returns.rows : [];
    const shown = (quotes.data ?? []).map((q) => withLiveTick(q, live.ticks.get(q.symbol)));
    const tiles = heatTiles(period, symbols, shown, rows);
    const weights = heatWeights(tiles, figures.data?.items ?? [], fx.rate);
    sized = weights.sized > 0;
    body = <Treemap period={period} tiles={tiles} weights={weights.weights} selected={selected} onOpen={onOpen} />;
  }

  return (
    <Card
      title="관심 종목 히트맵"
      meta={<span className="stocks-sub">{sized ? '크기는 시가총액' : '시가총액 자료가 없어 같은 크기'}, 색은 {colour}</span>}
      summary={HEATMAP_PERIOD_LABELS[period]}
      toolbar={
        /* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */
        <div className="stocks-segment" role="group" aria-label="기간">
          {HEATMAP_PERIODS.map((id) => (
            <button key={id} type="button" aria-pressed={period === id} onClick={() => setPeriod(id)}>
              {HEATMAP_PERIOD_LABELS[id]}
            </button>
          ))}
        </div>
      }
    >
      {body}
      <CacheStatus cached={figures} label="시가총액" />
    </Card>
  );
}

function Treemap({ period, tiles, weights, selected, onOpen }: {
  period: HeatmapPeriod;
  tiles: readonly HeatTile[];
  weights: readonly number[];
  selected: string | null;
  onOpen(symbol: string): void;
}) {
  const rects = treemap(weights, ASPECT);
  // Biggest first: the treemap fills from the top left, and the narrow two-column list reads in this order.
  const order = tiles.map((_, i) => i).sort((a, b) => (weights[b] as number) - (weights[a] as number) || a - b);
  const summary = heatSummary(tiles);
  const full = HEAT_FULL[period];
  return (
    <div className="heat">
      <div className="heat-box">
        {order.map((i) => {
          const tile = tiles[i] as HeatTile;
          const r = rects[i] as (typeof rects)[number];
          const shade = heatShade(tile.change, period);
          // Sides in heights of the box: a narrow or short tile drops its name (the tooltip and the
          // two-column list keep it), and a sliver shows nothing but its colour.
          const wide = r.w * ASPECT;
          const classes = [
            'heat-tile',
            r.w * r.h >= 0.14 && 'is-big',
            (wide < 0.42 || r.h < 0.24) && 'is-small',
            (wide < 0.26 || r.h < 0.15) && 'is-tiny',
            (wide < 0.14 || r.h < 0.09) && 'is-sliver',
            shade !== null && shade.strength >= HEAT_STRONG && 'is-strong',
          ].filter(Boolean).join(' ');
          const place = { '--x': `${r.x * 100}%`, '--y': `${r.y * 100}%`, '--w': `${r.w * 100}%`, '--h': `${r.h * 100}%` };
          return (
            <button
              key={tile.symbol}
              type="button"
              className={classes}
              aria-pressed={tile.symbol === selected}
              style={{ ...place, background: shade?.background } as CSSProperties}
              title={`${stockLabel(tile.symbol, tile.name)} ${formatRate(tile.change)} · ${tile.basis}`}
              aria-label={`${tile.name} ${formatRate(tile.change)}`}
              onClick={() => onOpen(tile.symbol)}
            >
              <span className="heat-name">{tile.name}</span>
              <span className="heat-rate num">{formatRate(tile.change)}</span>
            </button>
          );
        })}
      </div>
      <div className="heat-key">
        <span className="heat-scale" aria-hidden="true">
          <span className="num">{MINUS}{full}%</span>
          <i className="is-down" />
          <i className="is-up" />
          <span className="num">+{full}%</span>
        </span>
        <span>
          오름 {summary.up}, 내림 {summary.down}{summary.flat > 0 && `, 보합 ${summary.flat}`}, 같은 비중 평균{' '}
          <span className={`num stock-${toneOf(summary.mean)}`}>{formatRate(summary.mean)}</span>
        </span>
      </div>
      <p className="stocks-source-note">
        {period === '1d'
          ? '1일은 지금 시세의 전일 종가 대비 등락률(1분마다 갱신, 장이 쉬면 마지막 거래일 값)입니다.'
          : `${HEATMAP_PERIOD_LABELS[period]}은 종목마다 마지막 저장 종가로 잰 수익률이라 오늘 장중 움직임은 빠집니다.`}{' '}
        ±{full}% 이상은 같은 진하기입니다. 미국 종목의 시가총액은 원/달러 환율로 바꿔 비교합니다. 칸을 누르면 종목 화면을 엽니다.
      </p>
    </div>
  );
}
