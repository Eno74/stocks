import { type MouseEvent, useEffect, useRef, useState } from 'react';
import { LoginPanel } from '../dashboard/LoginPanel.tsx';
import { caches } from '../lib/cache.ts';
import { surfaceToDashboard, useDiveArrival } from '../lib/portalTransition.ts';
import { type RefreshTarget, requestRefresh, trackRefreshTarget } from '../lib/refresh.ts';
import { useActiveAccount } from '../lib/session.ts';
import { useCached } from '../lib/useCached.ts';
import { RefreshButton } from '../widgets/CacheStatus.tsx';
import { HoldingsPanel } from './HoldingsPanel.tsx';
import { MarketPanel } from './MarketPanel.tsx';
import { StockDetail } from './StockDetail.tsx';
import { TradesPanel } from './TradesPanel.tsx';
import { WatchlistPanel } from './WatchlistPanel.tsx';

type StocksTab = 'watchlist' | 'holdings' | 'trades' | 'market';

// Analysis and news tabs come later; adding one is a label here and a case below.
const TABS: readonly { id: StocksTab; label: string }[] = [
  { id: 'watchlist', label: '관심 종목' },
  { id: 'holdings', label: '보유' },
  { id: 'trades', label: '매매 기록' },
  { id: 'market', label: '시장' },
];

const TARGETS: readonly RefreshTarget[] = ['stocksMarket', 'stocksPortfolio', 'stocksLedger'];

async function refreshAll(): Promise<boolean> {
  const results = await Promise.all(TARGETS.map((target) => requestRefresh(target)));
  return results.every(Boolean);
}

/** Stocks page (#/stocks): tabs on the left, the selected symbol's quote and chart on the right. */
export function StocksPage() {
  const { session, account } = useActiveAccount();
  const root = useRef<HTMLElement>(null);
  const [tab, setTab] = useState<StocksTab>('watchlist');
  const [selected, setSelected] = useState<string | null>(null);
  const watchlist = useCached(caches.stocksWatchlist);
  const portfolio = useCached(caches.stocksPortfolio);

  useEffect(() => {
    const untrack = TARGETS.map((target) => trackRefreshTarget(target, {}));
    for (const target of TARGETS) void requestRefresh(target);
    return () => {
      for (const stop of untrack) stop();
    };
  }, []);

  const firstHolding = portfolio.data?.accounts.flatMap((a) => a.holdings)[0]?.symbol ?? null;
  const symbol = selected ?? watchlist.data?.[0] ?? firstHolding;

  useDiveArrival(root);
  const leaving = useRef<AbortController | null>(null);
  useEffect(() => () => leaving.current?.abort(), []);

  function back() {
    if (leaving.current || !root.current) return;
    const controller = new AbortController();
    leaving.current = controller;
    void surfaceToDashboard(root.current, controller.signal).finally(() => {
      if (leaving.current === controller) leaving.current = null;
    });
  }

  function onBarDoubleClick(event: MouseEvent<HTMLElement>) {
    if (event.target instanceof Element && event.target.closest('button, a, input, select, textarea')) return;
    back();
  }

  return (
    <main className="stocks" ref={root}>
      {/* biome-ignore lint/a11y/noStaticElementInteractions: double-click is a mouse shortcut for the back button */}
      <header className="stocks-bar stocks-panel" onDoubleClick={onBarDoubleClick}>
        <button type="button" className="pill pill-quiet" aria-label="대시보드로 돌아가기" onClick={back}>
          ← 대시보드
        </button>
        <h1>주식</h1>
        {account !== null && (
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
                  onClick={() => setTab(item.id)}
                >
                  {item.label}
                </button>
              ))}
            </div>
            <RefreshButton onRefresh={refreshAll} />
          </>
        )}
      </header>
      {account === null ? (
        <LoginPanel session={session} />
      ) : (
        <div className="stocks-body">
          <section
            className="stocks-main stocks-panel"
            role="tabpanel"
            id="stocks-tabpanel"
            aria-labelledby={`stocks-tab-${tab}`}
          >
            {tab === 'watchlist' && <WatchlistPanel selected={symbol} onSelect={setSelected} />}
            {tab === 'holdings' && <HoldingsPanel selected={symbol} onSelect={setSelected} />}
            {tab === 'trades' && <TradesPanel />}
            {tab === 'market' && <MarketPanel />}
          </section>
          <aside className="stocks-detail stocks-panel" aria-label="종목 상세">
            <StockDetail key={account.id} accountId={account.id} symbol={symbol} />
          </aside>
        </div>
      )}
    </main>
  );
}
