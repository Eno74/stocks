import { useEffect, useState } from 'react';
import { PageShell } from '../layout/PageShell.tsx';
import { PageTabPanel, PageTabs } from '../layout/PageTabs.tsx';
import { PageLayout } from '../layout/PageLayout.tsx';
import { caches } from '../lib/cache.ts';
import { type RefreshTarget, requestRefresh, trackRefreshTarget } from '../lib/refresh.ts';
import { pushHash, type StocksTab, stocksHash, stocksViewOf, useShownHash } from '../lib/route.ts';
import { signOut, useActiveAccount } from '../lib/session.ts';
import { useCached } from '../lib/useCached.ts';
import { Card } from '../ui/Card.tsx';
import { LoginPanel } from '../ui/LoginPanel.tsx';
import { MarketSchedule } from './MarketSchedule.tsx';
import { StockDetail } from './StockDetail.tsx';
import { StockSearch } from './StockSearch.tsx';
import { StocksHome } from './StocksHome.tsx';
import { useLive } from './live.ts';

const TABS: readonly { id: StocksTab; label: string }[] = [
  { id: 'home', label: '홈' },
  { id: 'stock', label: '종목' },
  { id: 'schedule', label: '일정' },
];

const TARGETS: readonly RefreshTarget[] = [
  'stocksMarket', 'stocksEvents', 'stocksWeather', 'stocksGrades',
];

/** Keeps the stocks data fresh while a stocks view is on screen. */
export function useStocksRefresh(): void {
  useEffect(() => {
    const untrack = TARGETS.map((target) => trackRefreshTarget(target));
    for (const target of TARGETS) void requestRefresh(target);
    return () => {
      for (const stop of untrack) stop();
    };
  }, []);
}

/** The symbol the stock tab shows before one is picked: the first watchlist symbol. */
export function useDefaultSymbol(): string | null {
  return useCached(caches.stocksWatchlist).data?.[0] ?? null;
}

/** "15:30 기준" for today, "11. 18. 15:30 기준" for an older quote. */
function quoteTimeLabel(epochMs: number): string {
  const at = new Date(epochMs);
  const time = at.toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', hour12: false });
  const sameDay = at.toDateString() === new Date().toDateString();
  return sameDay ? `${time} 기준` : `${at.toLocaleDateString('ko-KR', { month: 'numeric', day: 'numeric' })} ${time} 기준`;
}

/** Schedule tab (one card). */
export function StocksScheduleLayout() {
  return (
    <PageLayout page="stocksSchedule" cards={{ schedule: <Card title="일정"><MarketSchedule days={400} label="일정" /></Card> }} />
  );
}

/**
 * The page: home, one symbol's detail and schedule tabs.
 * Each tab is its own hash (lib/route.ts stocksHash), so the browser's back button
 * walks back through the tabs.
 */
export function StocksPage() {
  const { session, account } = useActiveAccount();
  const { tab, symbol: shownSymbol } = stocksViewOf(useShownHash());
  // The last symbol opened stays picked on the other tabs and is where the stock tab returns.
  const [selected, setSelected] = useState<string | null>(shownSymbol);
  if (shownSymbol !== null && shownSymbol !== selected) setSelected(shownSymbol);
  const fallback = useDefaultSymbol();
  useStocksRefresh();

  const symbol = shownSymbol ?? selected ?? fallback;

  function openSymbol(next: string) {
    pushHash(stocksHash('stock', next));
  }

  return (
    <PageShell
      className="stocks"
      bar={account !== null && (
        <>
          <PageTabs name="stocks" label="주식 화면" current={tab}
            tabs={TABS.map((item) => ({ ...item, hash: stocksHash(item.id, selected) }))} />
          <div className="stocks-bar-search">
            <StockSearch onPick={(result) => openSymbol(result.symbol)} action="보기" clearOnPick placeholder="종목 이름·코드" />
          </div>
          <QuoteTime />
          <button type="button" className="pill pill-quiet page-bar-end" title={account.email} onClick={() => void signOut()}>
            로그아웃
          </button>
        </>
      )}
    >
      {account === null ? (
        <LoginPanel session={session} />
      ) : (
        <PageTabPanel name="stocks" current={tab}>
          {tab === 'home' && <StocksHome selected={symbol} onOpen={openSymbol} />}
          {tab === 'stock' && <StockDetail key={account.id} accountId={account.id} symbol={symbol} />}
          {tab === 'schedule' && <StocksScheduleLayout />}
        </PageTabPanel>
      )}
    </PageShell>
  );
}

/** Time of the newest quote or live trade; its own component so ticks re-render only this label. */
function QuoteTime() {
  const quotes = useCached(caches.stocksQuotes);
  const live = useLive();
  const times = [...(quotes.data ?? []).map((q) => q.at), ...[...live.ticks.values()].map((t) => t.at)];
  const latest = Math.max(...times.map((at) => (at === null ? Number.NaN : Date.parse(at))).filter(Number.isFinite));
  return Number.isFinite(latest) ? <span className="stocks-sub">시세 {quoteTimeLabel(latest)}</span> : null;
}
