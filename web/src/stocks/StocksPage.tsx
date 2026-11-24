import { useEffect, useState } from 'react';
import { LoginPanel } from '../dashboard/LoginPanel.tsx';
import { DivePage } from '../layout/DivePage.tsx';
import { PageLayout } from '../layout/PageLayout.tsx';
import { caches } from '../lib/cache.ts';
import { type RefreshTarget, requestRefresh, trackRefreshTarget } from '../lib/refresh.ts';
import { type StocksTab, stocksHash, stocksViewOf, useShownHash } from '../lib/route.ts';
import { useActiveAccount } from '../lib/session.ts';
import { useCached } from '../lib/useCached.ts';
import { Card } from '../widgets/Card.tsx';
import { HoldingsPanel } from './HoldingsPanel.tsx';
import { MarketSchedule } from './MarketSchedule.tsx';
import { StockDetail } from './StockDetail.tsx';
import { StockSearch } from './StockSearch.tsx';
import { StocksHome } from './StocksHome.tsx';
import { TradesPanel } from './TradesPanel.tsx';

const TABS: readonly { id: StocksTab; label: string }[] = [
  { id: 'home', label: '홈' },
  { id: 'stock', label: '종목' },
  { id: 'holdings', label: '보유' },
  { id: 'trades', label: '매매 기록' },
  { id: 'schedule', label: '일정' },
];

const TARGETS: readonly RefreshTarget[] = [
  'stocksMarket', 'stocksPortfolio', 'stocksLedger', 'stocksEvents', 'stocksWeather', 'stocksGrades', 'stocksRules',
];

/** Keeps the stocks data fresh while a stocks view is on screen. */
export function useStocksRefresh(): void {
  useEffect(() => {
    const untrack = TARGETS.map((target) => trackRefreshTarget(target, {}));
    for (const target of TARGETS) void requestRefresh(target);
    return () => {
      for (const stop of untrack) stop();
    };
  }, []);
}

/** The symbol the stock tab shows before one is picked: the first watchlist symbol, else the first holding. */
export function useDefaultSymbol(): string | null {
  const watchlist = useCached(caches.stocksWatchlist);
  const portfolio = useCached(caches.stocksPortfolio);
  const firstHolding = portfolio.data?.accounts.flatMap((a) => a.holdings)[0]?.symbol ?? null;
  return watchlist.data?.[0] ?? firstHolding;
}

/** "15:30 기준" for today, "11. 18. 15:30 기준" for an older quote. */
function quoteTimeLabel(epochMs: number): string {
  const at = new Date(epochMs);
  const time = at.toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', hour12: false });
  const sameDay = at.toDateString() === new Date().toDateString();
  return sameDay ? `${time} 기준` : `${at.toLocaleDateString('ko-KR', { month: 'numeric', day: 'numeric' })} ${time} 기준`;
}

/** Holdings tab (one card). */
export function StocksHoldingsLayout({ selected, onOpen }: { selected: string | null; onOpen(symbol: string): void }) {
  return (
    <PageLayout page="stocksHoldings" cards={{ holdings: <Card><HoldingsPanel selected={selected} onSelect={onOpen} /></Card> }} />
  );
}

/** Trades tab (one card). */
export function StocksTradesLayout() {
  return <PageLayout page="stocksTrades" cards={{ trades: <Card><TradesPanel /></Card> }} />;
}

/** Schedule tab (one card). */
export function StocksScheduleLayout() {
  return (
    <PageLayout page="stocksSchedule" cards={{ schedule: <Card title="일정"><MarketSchedule days={400} label="일정" /></Card> }} />
  );
}

/**
 * Stocks page (#/stocks): home, one symbol's detail, holdings, trades and schedule tabs.
 * Each tab is its own hash (lib/route.ts stocksHash), so the browser's back button
 * walks back through the tabs before it leaves for the dashboard.
 */
export function StocksPage() {
  const { session, account } = useActiveAccount();
  const { tab, symbol: shownSymbol } = stocksViewOf(useShownHash());
  // The last symbol opened stays picked on the other tabs and is where the stock tab returns.
  const [selected, setSelected] = useState<string | null>(shownSymbol);
  if (shownSymbol !== null && shownSymbol !== selected) setSelected(shownSymbol);
  const quotes = useCached(caches.stocksQuotes);
  const fallback = useDefaultSymbol();
  useStocksRefresh();

  const symbol = shownSymbol ?? selected ?? fallback;
  const latestQuote = Math.max(...(quotes.data ?? []).map((q) => (q.at === null ? Number.NaN : Date.parse(q.at))).filter(Number.isFinite));

  /** Pushes a history entry, except for the page already shown. */
  function go(hash: string) {
    if (location.hash !== hash) location.hash = hash;
  }

  function openSymbol(next: string) {
    go(stocksHash('stock', next));
  }

  return (
    <DivePage
      className="stocks"
      bar={account !== null && (
        <>
          <div className="stocks-tabs" role="tablist" aria-label="주식 화면">
            {TABS.map((item) => (
              <button
                key={item.id}
                type="button"
                role="tab"
                id={`stocks-tab-${item.id}`}
                aria-selected={tab === item.id}
                aria-controls="stocks-tabpanel"
                className="stocks-tab"
                onClick={() => go(stocksHash(item.id, selected))}
              >
                {item.label}
              </button>
            ))}
          </div>
          <div className="stocks-bar-search">
            <StockSearch onPick={(result) => openSymbol(result.symbol)} action="보기" clearOnPick placeholder="종목 이름·코드" />
          </div>
          {Number.isFinite(latestQuote) && <span className="stocks-sub">시세 {quoteTimeLabel(latestQuote)}</span>}
        </>
      )}
    >
      {account === null ? (
        <LoginPanel session={session} />
      ) : (
        <div className="stocks-tabpanel" role="tabpanel" id="stocks-tabpanel" aria-labelledby={`stocks-tab-${tab}`}>
          {tab === 'home' && <StocksHome selected={symbol} onOpen={openSymbol} />}
          {tab === 'stock' && <StockDetail key={account.id} accountId={account.id} symbol={symbol} />}
          {tab === 'holdings' && <StocksHoldingsLayout selected={symbol} onOpen={openSymbol} />}
          {tab === 'trades' && <StocksTradesLayout />}
          {tab === 'schedule' && <StocksScheduleLayout />}
        </div>
      )}
    </DivePage>
  );
}
