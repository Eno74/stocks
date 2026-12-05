import { type ReactNode, useState } from 'react';
import { caches } from '../lib/cache.ts';
import { MINUS } from '../lib/format.ts';
import { useCached } from '../lib/useCached.ts';
import { Card, CardState } from '../ui/Card.tsx';
import {
  HEAT_FULL,
  HEATMAP_PERIOD_LABELS,
  HEATMAP_PERIODS,
  type HeatmapPeriod,
  type HeatTile,
  heatGroups,
  heatShade,
  heatSummary,
  heatTiles,
} from './heatmap.ts';
import { useLive, withLiveTick } from './live.ts';
import type { ReturnsState } from './ReturnsCard.tsx';
import { formatRate, toneOf } from './stocks.ts';

/**
 * 관심 종목 히트맵 card of the stocks home: a tile per watchlist symbol colored by its move. It asks
 * for nothing of its own: the day reads the cached quotes (and any live ticks already streaming), the
 * week and month the returns the page fetched for the period-returns card.
 */
export function HeatmapCard({ returns, selected, onOpen }: {
  returns: ReturnsState | null;
  selected: string | null;
  onOpen(symbol: string): void;
}) {
  const [period, setPeriod] = useState<HeatmapPeriod>('1d');
  const watchlist = useCached(caches.stocksWatchlist);
  const quotes = useCached(caches.stocksQuotes);
  const live = useLive();
  const symbols = watchlist.data;

  let body: ReactNode;
  if (symbols === null) {
    body = <CardState kind={watchlist.error === null ? 'loading' : 'error'}>{watchlist.error?.message ?? '관심 종목을 불러오는 중입니다…'}</CardState>;
  } else if (symbols.length === 0) {
    body = <CardState kind="empty">관심 종목이 없습니다. 편집에서 종목을 추가하세요.</CardState>;
  } else if (period !== '1d' && returns === null) {
    body = <CardState kind="loading">기간 수익률을 계산하는 중입니다…</CardState>;
  } else if (period !== '1d' && returns !== null && 'error' in returns) {
    body = <CardState kind="error">{returns.error}</CardState>;
  } else {
    const rows = returns !== null && 'rows' in returns ? returns.rows : [];
    const shown = (quotes.data ?? []).map((q) => withLiveTick(q, live.ticks.get(q.symbol)));
    const tiles = heatTiles(period, symbols, shown, rows);
    body = <HeatmapBody period={period} tiles={tiles} selected={selected} onOpen={onOpen} />;
  }

  return (
    <Card
      title="관심 종목 히트맵"
      meta={<span className="stocks-sub">{period === '1d' ? '현재가 · 전일 종가 대비' : '저장된 일봉 종가 · 매일 장 마감 후 갱신'}</span>}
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
    </Card>
  );
}

function HeatmapBody({ period, tiles, selected, onOpen }: {
  period: HeatmapPeriod;
  tiles: readonly HeatTile[];
  selected: string | null;
  onOpen(symbol: string): void;
}) {
  const summary = heatSummary(tiles);
  const full = HEAT_FULL[period];
  return (
    <div className="stocks-heatmap">
      <p className="stocks-heatmap-summary">
        <span className="stock-up">오름 {summary.up}</span>
        <span className="stock-down">내림 {summary.down}</span>
        {summary.flat > 0 && <span className="stock-flat">보합 {summary.flat}</span>}
        <span>
          같은 비중 평균 <strong className={`stock-${toneOf(summary.mean)}`}>{formatRate(summary.mean)}</strong>
        </span>
      </p>
      {heatGroups(tiles).map((group) => (
        <section key={group.market} aria-label={group.label}>
          <h3 className="stocks-sub">{group.label}</h3>
          <ul className="stocks-heatmap-tiles">
            {group.tiles.map((tile) => (
              <li key={tile.symbol}>
                <button
                  type="button"
                  className="stocks-heatmap-tile"
                  aria-pressed={tile.symbol === selected}
                  style={{ background: heatShade(tile.change, period) }}
                  title={`${tile.name} (${tile.symbol}) ${formatRate(tile.change)} · ${tile.basis}`}
                  onClick={() => onOpen(tile.symbol)}
                >
                  <span className="stocks-heatmap-name">{tile.name}</span>
                  <strong>{formatRate(tile.change)}</strong>
                  <span className="stocks-sub">{tile.symbol}</span>
                </button>
              </li>
            ))}
          </ul>
        </section>
      ))}
      <div className="stocks-heatmap-legend" aria-hidden="true">
        {[-full, -full / 2, 0, full / 2, full].map((value) => (
          <span key={value} style={{ background: heatShade(value, period) }}>
            {value === 0 ? '0' : `${value > 0 ? '+' : MINUS}${Math.abs(value)}%`}
          </span>
        ))}
      </div>
      <p className="stocks-sub">
        {period === '1d'
          ? '1일은 지금 시세의 전일 종가 대비 등락률입니다(1분마다 갱신, 장이 쉬면 마지막 거래일 값).'
          : `${HEATMAP_PERIOD_LABELS[period]} 등락률은 종목마다 마지막 저장 종가와 그 기간 전 종가(휴장이면 직전 거래일)로 잰 수정 종가 수익률이라 오늘 장중 움직임은 들어가지 않습니다.`}{' '}
        ±{full}% 이상은 같은 진하기이고, 오름은 빨강·내림은 파랑입니다. 종목마다 자기 통화로 재고, 평균은 보유 수량 없이 같은 비중입니다.
        칸을 누르면 종목 탭을 엽니다.
      </p>
    </div>
  );
}
