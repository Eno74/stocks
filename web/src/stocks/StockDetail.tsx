import { useEffect, useRef, useState } from 'react';
import { getStockQuotes } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import type { StockCandle, StockInterval, StockQuote } from '../lib/model.ts';
import { loadStockCandles } from '../lib/stockCandles.ts';
import { CHART_PERIODS, currencyOf, formatPrice, formatRate, formatSignedPrice, marketOf, periodCandles, toneOf } from '../lib/stocks.ts';
import { useCached } from '../lib/useCached.ts';
import { formatTime } from '../widgets/CacheStatus.tsx';
import { StockChart } from './StockChart.tsx';

const INTERVALS: readonly { id: StockInterval; label: string }[] = [
  { id: 'day', label: '일봉' },
  { id: 'week', label: '주봉' },
  { id: 'month', label: '월봉' },
];

function defaultBars(interval: StockInterval): number | null {
  return CHART_PERIODS[interval].find((p) => p.default)?.bars ?? null;
}

type ChartState =
  | { kind: 'loading' }
  | { kind: 'done'; candles: StockCandle[] }
  | { kind: 'failed'; message: string };

function messageOf(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

/** Quote and candle chart of one symbol. */
export function StockDetail({ accountId, symbol }: { accountId: number; symbol: string | null }) {
  const quotes = useCached(caches.stocksQuotes);
  const cachedQuote = symbol === null ? undefined : quotes.data?.find((q) => q.symbol === symbol);
  const [ownQuote, setOwnQuote] = useState<{ symbol: string; quote: StockQuote | null; error: string | null } | null>(null);
  const [interval, setChartInterval] = useState<StockInterval>('day');
  const [bars, setBars] = useState<number | null>(defaultBars('day'));
  const [chart, setChart] = useState<ChartState>({ kind: 'loading' });
  // Each market refresh rewrites the indices cache, so its fetch time doubles as the refresh tick
  // for the symbol-specific requests below (a holding outside the watchlist, and the chart).
  const tick = useCached(caches.stocksIndices).fetchedAt;
  const chartKey = useRef<string | null>(null);

  const needsQuote = symbol !== null && cachedQuote === undefined;
  useEffect(() => {
    if (!needsQuote || symbol === null) return;
    void tick;
    let current = true;
    getStockQuotes([symbol]).then(
      (list) => { if (current) setOwnQuote({ symbol, quote: list[0] ?? null, error: null }); },
      (err: unknown) => {
        if (current) setOwnQuote({ symbol, quote: null, error: messageOf(err, '시세를 가져오지 못했습니다.') });
      },
    );
    return () => { current = false; };
  }, [needsQuote, symbol, tick]);

  useEffect(() => {
    if (symbol === null) return;
    void tick;
    let current = true;
    const key = `${accountId}|${symbol}|${interval}`;
    // A tick refresh keeps the drawn chart; only a new symbol or interval shows the loading text.
    if (chartKey.current !== key) setChart({ kind: 'loading' });
    chartKey.current = key;
    loadStockCandles(accountId, symbol, interval).then(
      (candles) => { if (current) setChart({ kind: 'done', candles }); },
      (err: unknown) => {
        if (current) setChart({ kind: 'failed', message: messageOf(err, '차트를 가져오지 못했습니다.') });
      },
    );
    return () => { current = false; };
  }, [accountId, symbol, interval, tick]);

  if (symbol === null) return <p className="stocks-note">종목을 고르면 시세와 차트가 여기에 보입니다.</p>;

  const own = ownQuote?.symbol === symbol ? ownQuote : null;
  const quote = cachedQuote ?? own?.quote ?? null;
  const currency = quote?.currency ?? currencyOf(symbol);
  const shown = chart.kind === 'done' ? periodCandles(chart.candles, bars) : [];

  return (
    <div className="stocks-detail-body">
      <header className="stocks-quote">
        <h2>{quote?.name ?? symbol}</h2>
        <p className="stocks-sub">{symbol} · {quote?.market ?? marketOf(symbol)}</p>
        {quote !== null ? (
          <p className="stocks-quote-line">
            <strong className="stocks-quote-price">{formatPrice(quote.price, currency)}</strong>
            <span className={`stock-${toneOf(quote.changeRate ?? quote.change)}`}>
              {formatSignedPrice(quote.change, currency)} {formatRate(quote.changeRate)}
            </span>
            {quote.at !== null && <span className="stocks-sub">{formatTime(Date.parse(quote.at))} 기준</span>}
          </p>
        ) : own?.error ? (
          <p className="cache-error" role="alert">{own.error}</p>
        ) : own !== null ? (
          <p className="stocks-note">시세 없음</p>
        ) : (
          <p className="stocks-note" role="status">시세를 불러오는 중입니다…</p>
        )}
      </header>
      <div className="stocks-chart-controls">
        {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */}
        <div className="stocks-toggle" role="group" aria-label="봉 단위">
          {INTERVALS.map((item) => (
            <button
              key={item.id}
              type="button"
              className="pill pill-quiet"
              aria-pressed={interval === item.id}
              onClick={() => {
                setChartInterval(item.id);
                setBars(defaultBars(item.id));
              }}
            >
              {item.label}
            </button>
          ))}
        </div>
        {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */}
        <div className="stocks-toggle" role="group" aria-label="기간">
          {CHART_PERIODS[interval].map((period) => (
            <button
              key={period.label}
              type="button"
              className="pill pill-quiet"
              aria-pressed={bars === period.bars}
              onClick={() => setBars(period.bars)}
            >
              {period.label}
            </button>
          ))}
        </div>
      </div>
      {chart.kind === 'loading' && <p className="stocks-note" role="status">차트를 불러오는 중입니다…</p>}
      {chart.kind === 'failed' && <p className="cache-error" role="alert">{chart.message}</p>}
      {chart.kind === 'done' && shown.length === 0 && <p className="stocks-note">표시할 시세가 없습니다.</p>}
      {shown.length > 0 && <StockChart candles={shown} currency={currency} />}
    </div>
  );
}
