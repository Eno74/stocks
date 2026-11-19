import { type MouseEvent, useEffect, useRef, useState } from 'react';
import { LoginPanel } from '../dashboard/LoginPanel.tsx';
import { caches } from '../lib/cache.ts';
import { surfaceToDashboard, useDiveArrival } from '../lib/portalTransition.ts';
import { type RefreshTarget, requestRefresh, trackRefreshTarget } from '../lib/refresh.ts';
import { useActiveAccount } from '../lib/session.ts';
import { useCached } from '../lib/useCached.ts';
import { RefreshButton } from '../widgets/CacheStatus.tsx';
import { HoldingsPanel } from './HoldingsPanel.tsx';
import { PlannedNote } from './PlannedNote.tsx';
import { StockDetail } from './StockDetail.tsx';
import { StockSearch } from './StockSearch.tsx';
import { StocksHome } from './StocksHome.tsx';
import { TradesPanel } from './TradesPanel.tsx';

type StocksTab = 'home' | 'stock' | 'holdings' | 'trades' | 'schedule';

const TABS: readonly { id: StocksTab; label: string }[] = [
  { id: 'home', label: '홈' },
  { id: 'stock', label: '종목' },
  { id: 'holdings', label: '보유' },
  { id: 'trades', label: '매매 기록' },
  { id: 'schedule', label: '일정' },
];

const TARGETS: readonly RefreshTarget[] = ['stocksMarket', 'stocksPortfolio', 'stocksLedger'];

async function refreshAll(): Promise<boolean> {
  const results = await Promise.all(TARGETS.map((target) => requestRefresh(target)));
  return results.every(Boolean);
}

/** "15:30 기준" for today, "11. 18. 15:30 기준" for an older quote. */
function quoteTimeLabel(epochMs: number): string {
  const at = new Date(epochMs);
  const time = at.toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', hour12: false });
  const sameDay = at.toDateString() === new Date().toDateString();
  return sameDay ? `${time} 기준` : `${at.toLocaleDateString('ko-KR', { month: 'numeric', day: 'numeric' })} ${time} 기준`;
}

/** Stocks page (#/stocks): home, one symbol's detail, holdings, trades and schedule tabs. */
export function StocksPage() {
  const { session, account } = useActiveAccount();
  const root = useRef<HTMLElement>(null);
  const [tab, setTab] = useState<StocksTab>('home');
  const [selected, setSelected] = useState<string | null>(null);
  const watchlist = useCached(caches.stocksWatchlist);
  const portfolio = useCached(caches.stocksPortfolio);
  const quotes = useCached(caches.stocksQuotes);

  useEffect(() => {
    const untrack = TARGETS.map((target) => trackRefreshTarget(target, {}));
    for (const target of TARGETS) void requestRefresh(target);
    return () => {
      for (const stop of untrack) stop();
    };
  }, []);

  const firstHolding = portfolio.data?.accounts.flatMap((a) => a.holdings)[0]?.symbol ?? null;
  const symbol = selected ?? watchlist.data?.[0] ?? firstHolding;
  const latestQuote = Math.max(...(quotes.data ?? []).map((q) => (q.at === null ? Number.NaN : Date.parse(q.at))).filter(Number.isFinite));

  function openSymbol(next: string) {
    setSelected(next);
    setTab('stock');
  }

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
            <div className="stocks-bar-search">
              <StockSearch onPick={(result) => openSymbol(result.symbol)} action="보기" clearOnPick placeholder="종목 이름·코드" />
            </div>
            {Number.isFinite(latestQuote) && <span className="stocks-sub">시세 {quoteTimeLabel(latestQuote)}</span>}
            <RefreshButton onRefresh={refreshAll} />
          </>
        )}
      </header>
      {account === null ? (
        <LoginPanel session={session} />
      ) : (
        <div className="stocks-tabpanel" role="tabpanel" id="stocks-tabpanel" aria-labelledby={`stocks-tab-${tab}`}>
          {tab === 'home' && <StocksHome selected={symbol} onOpen={openSymbol} />}
          {tab === 'stock' && <StockDetail key={account.id} accountId={account.id} symbol={symbol} />}
          {tab === 'holdings' && (
            <section className="stocks-panel stocks-card">
              <HoldingsPanel selected={symbol} onSelect={openSymbol} />
            </section>
          )}
          {tab === 'trades' && (
            <section className="stocks-panel stocks-card">
              <TradesPanel />
            </section>
          )}
          {tab === 'schedule' && (
            <section className="stocks-panel stocks-card" aria-labelledby="stocks-schedule-h">
              <div className="stocks-card-head"><h2 id="stocks-schedule-h">일정</h2></div>
              <PlannedNote what="실적 발표, 배당 기준일, 경제 지표, 옵션 만기" />
            </section>
          )}
        </div>
      )}
    </main>
  );
}
