import { caches } from '../lib/cache.ts';
import { useCached } from '../lib/useCached.ts';
import { Change, Num } from '../ui/Figure.tsx';
import { TradingStrip } from '../ui/TradingStrip.tsx';
import { LIVE_FRESH_MS, useLive } from './live.ts';
import { useUsdKrw, vixOf } from './MarketWeather.tsx';
import { formatSignalValue, signalOf } from './marketWeather.ts';
import type { MarketIndexCode } from './model.ts';
import { formatIndex } from './stocks.ts';

const INDICES: readonly { code: MarketIndexCode; label: string }[] = [
  { code: 'KOSPI', label: '코스피' },
  { code: 'KOSDAQ', label: '코스닥' },
  { code: 'SPX', label: 'S&P 500' },
  { code: 'COMP', label: '나스닥' },
];

/** One figure of the strip: name, value and the day's change; "—" for a value not fetched or failed. */
function Quote({ label, value, change, unit = '%' }: { label: string; value: string | null; change: number | null; unit?: '%' | '%p' }) {
  return (
    <li>
      <span className="strip-name">{label}</span>
      <Num text={value ?? '—'} />
      {value !== null && change !== null && <Change value={change} unit={unit} />}
    </li>
  );
}

/**
 * The strip under the top bar on every view: the indices, the won-dollar rate, VIX and the US 10-year
 * yield with their day's change, the time of the newest quote, then the auto-trading state (a press opens
 * the trading panel) and the links to the screens of the trading record. It
 * scrolls sideways on its own when the screen is too narrow, so it takes focus for the arrow keys.
 */
export function MarketStrip() {
  const indices = useCached(caches.stocksIndices).data;
  const weather = useCached(caches.stocksWeather).data;
  const fx = useUsdKrw();
  const vix = vixOf(weather);
  const us10y = signalOf(weather, 'us10y');
  const us10yBefore = us10y?.history.at(-2)?.value;
  return (
    // biome-ignore lint/a11y/noNoninteractiveTabindex: a region that scrolls sideways needs focus to scroll by keyboard
    <section className="strip" aria-label="시장 지표" tabIndex={0}>
      <ul className="strip-quotes">
        {INDICES.map(({ code, label }) => {
          const index = indices?.find((item) => item.code === code);
          return (
            <Quote key={code} label={label} value={index?.value == null ? null : formatIndex(index.value)}
              change={index?.error === null ? index.changeRate : null} />
          );
        })}
        <Quote label="원/달러" value={fx.rate === null ? null : formatIndex(fx.rate)} change={fx.changeRate} />
        <Quote label="VIX" value={vix === null ? null : formatSignalValue('vix', vix.value)} change={vix?.changeRate ?? null} />
        <Quote label="미 10년" value={us10y?.value == null ? null : formatSignalValue('us10y', us10y.value)}
          change={us10y?.value == null || us10yBefore === undefined ? null : us10y.value - us10yBefore} unit="%p" />
      </ul>
      <QuoteTime />
      <TradingStrip />
    </section>
  );
}

/** "15:30 기준" for today, "11. 18. 15:30 기준" for an older quote. */
function quoteTimeLabel(epochMs: number): string {
  const at = new Date(epochMs);
  const time = at.toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', hour12: false });
  const sameDay = at.toDateString() === new Date().toDateString();
  return sameDay ? `${time} 기준` : `${at.toLocaleDateString('ko-KR', { month: 'numeric', day: 'numeric' })} ${time} 기준`;
}

/**
 * Time of the newest quote or live trade; its own component so ticks re-render only this label.
 * A trade in the last 90 seconds shows as 실시간 with the second.
 */
function QuoteTime() {
  const quotes = useCached(caches.stocksQuotes);
  const live = useLive();
  const ticks = [...live.ticks.values()].map((t) => Date.parse(t.at)).filter(Number.isFinite);
  const latestTick = Math.max(...ticks);
  if (Number.isFinite(latestTick) && Date.now() - latestTick < LIVE_FRESH_MS) {
    const time = new Date(latestTick).toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
    return <span className="stock-live is-live strip-time">실시간 {time}</span>;
  }
  const times = (quotes.data ?? []).map((q) => (q.at === null ? Number.NaN : Date.parse(q.at)));
  const latest = Math.max(...[...times, latestTick].filter(Number.isFinite));
  return Number.isFinite(latest) ? <span className="strip-time">시세 {quoteTimeLabel(latest)}</span> : null;
}
