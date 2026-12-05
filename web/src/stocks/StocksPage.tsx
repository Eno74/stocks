import { useEffect, useState } from 'react';
import { Drawer } from '../layout/Drawer.tsx';
import { PageShell } from '../layout/PageShell.tsx';
import { PageTabPanel, PageTabs } from '../layout/PageTabs.tsx';
import { PageLayout } from '../layout/PageLayout.tsx';
import { useRailColumn } from '../layout/Workspace.tsx';
import { caches } from '../lib/cache.ts';
import { type RefreshTarget, requestRefresh, trackRefreshTarget } from '../lib/refresh.ts';
import { pushHash, type StockSub, type StocksTab, stocksHash, stocksViewOf, useShownHash } from '../lib/route.ts';
import { signOut, useActiveAccount } from '../lib/session.ts';
import { useCached } from '../lib/useCached.ts';
import { Card } from '../ui/Card.tsx';
import { LoginPanel } from '../ui/LoginPanel.tsx';
import { MarketSchedule } from './MarketSchedule.tsx';
import { StockDetail } from './StockDetail.tsx';
import { StockSearch } from './StockSearch.tsx';
import { HOME_SECTIONS, homeSectionId, StocksHome } from './StocksHome.tsx';
import { LIVE_FRESH_MS, useLive } from './live.ts';
import { useUsdKrw } from './MarketWeather.tsx';
import { SignedChange } from './SignedChange.tsx';
import { formatIndex } from './stocks.ts';
import { WatchRail } from './WatchRail.tsx';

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
 * Each tab (and each sub-tab of the stock tab) is its own hash (lib/route.ts stocksHash), so the
 * browser's back button walks back through the tabs.
 */
export function StocksPage() {
  const { session, account } = useActiveAccount();
  const hash = useShownHash();
  const { tab, symbol: shownSymbol, sub } = stocksViewOf(hash);
  // The last symbol opened stays picked on the other tabs and is where the stock tab returns,
  // on the sub-tab last shown.
  const [selected, setSelected] = useState<string | null>(shownSymbol);
  if (shownSymbol !== null && shownSymbol !== selected) setSelected(shownSymbol);
  const [selectedSub, setSelectedSub] = useState<StockSub>(sub);
  if (tab === 'stock' && sub !== selectedSub) setSelectedSub(sub);
  // Phones fold the search into a button in the bar.
  const [searching, setSearching] = useState(false);
  // Below 900px the watchlist rail is a drawer the bar's menu button opens. It belongs to the view it was
  // opened on, so picking a symbol or going back closes it.
  const railColumn = useRailColumn();
  const [drawerHash, setDrawerHash] = useState<string | null>(null);
  const hasRail = account !== null && tab !== 'schedule';
  const drawer = drawerHash === hash && hasRail && !railColumn;
  // A screen widened past 900px shows the rail in its column instead; narrowing it again keeps it closed.
  if (drawerHash !== null && railColumn) setDrawerHash(null);
  const fallback = useDefaultSymbol();
  useStocksRefresh();

  const symbol = shownSymbol ?? selected ?? fallback;

  function openSymbol(next: string, nextSub: StockSub = 'overview') {
    setSearching(false);
    setDrawerHash(null);
    pushHash(stocksHash('stock', next, nextSub));
  }

  const railNote = tab === 'stock'
    ? railColumn ? '행을 누르면 가운데가 바뀝니다' : '행을 누르면 서랍이 닫히고 종목이 바뀝니다'
    : railColumn ? '행을 누르면 종목 화면으로' : '행을 누르면 서랍이 닫히고 종목 화면으로';
  const rail = hasRail ? (
    <WatchRail
      accountId={account.id}
      selected={tab === 'stock' ? symbol : null}
      note={railNote}
      // Another symbol keeps the stock tab's sub-tab on screen.
      onOpen={(next) => openSymbol(next, tab === 'stock' ? sub : 'overview')}
    />
  ) : null;

  return (
    <PageShell
      className="stocks"
      bar={account !== null && (
        <>
          {hasRail && !railColumn && (
            <button type="button" className="pill pill-quiet stocks-bar-menu" aria-label="관심 종목 열기" aria-haspopup="dialog"
              aria-expanded={drawer} onClick={() => setDrawerHash(hash)}>
              <svg viewBox="0 0 24 24" width="20" height="20" aria-hidden="true">
                <path d="M4 7h16M4 12h16M4 17h16" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />
              </svg>
            </button>
          )}
          <h1 className="stocks-bar-title">주식</h1>
          <PageTabs name="stocks" label="주식 화면" current={tab}
            tabs={TABS.map((item) => ({ ...item, hash: stocksHash(item.id, selected, selectedSub) }))} />
          {tab === 'home' && (
            <nav className="stocks-bar-sections" aria-label="홈 구역">
              {HOME_SECTIONS.map((item) => (
                <a key={item.id} className="pill" href={`#${homeSectionId(item.id)}`}
                  onClick={(event) => {
                    // The hash picks the tab, so the jump scrolls instead of following the link.
                    event.preventDefault();
                    document.getElementById(homeSectionId(item.id))?.scrollIntoView({ block: 'start', behavior: 'smooth' });
                  }}>
                  {item.title}
                </a>
              ))}
            </nav>
          )}
          <button type="button" className="pill pill-quiet stocks-bar-search-toggle" aria-expanded={searching}
            aria-controls="stocks-bar-search" aria-label="종목 검색" onClick={() => setSearching((open) => !open)}>
            <svg viewBox="0 0 24 24" width="20" height="20" aria-hidden="true">
              <circle cx="11" cy="11" r="7" fill="none" stroke="currentColor" strokeWidth="2" />
              <path d="m16.5 16.5 4 4" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />
            </svg>
          </button>
          <IndexTicker />
          {/* On wide screens the rail's search takes over, except on the schedule tab that has no rail. */}
          <div id="stocks-bar-search"
            className={['stocks-bar-search', searching && 'is-open', tab !== 'schedule' && 'is-railed'].filter(Boolean).join(' ')}>
            <StockSearch onPick={(result) => openSymbol(result.symbol)} action="보기" clearOnPick placeholder="종목 이름·코드" />
          </div>
          <QuoteTime />
          <button type="button" className={searching ? 'pill pill-quiet page-bar-end is-open' : 'pill pill-quiet page-bar-end'}
            title={account.email} onClick={() => void signOut()}>
            로그아웃
          </button>
        </>
      )}
    >
      {account === null ? (
        <LoginPanel session={session} />
      ) : (
        <PageTabPanel name="stocks" current={tab}>
          {tab === 'home' && <StocksHome rail={railColumn ? rail : null} selected={symbol} onOpen={openSymbol} />}
          {tab === 'stock' && (
            <StockDetail key={account.id} accountId={account.id} symbol={symbol} sub={sub} rail={railColumn ? rail : null} />
          )}
          {tab === 'schedule' && <StocksScheduleLayout />}
          {drawer && <Drawer label="관심 종목" onClose={() => setDrawerHash(null)}>{rail}</Drawer>}
        </PageTabPanel>
      )}
    </PageShell>
  );
}

const TICKER: readonly { code: 'KOSPI' | 'KOSDAQ' | 'COMP'; label: string }[] = [
  { code: 'KOSPI', label: '코스피' },
  { code: 'KOSDAQ', label: '코스닥' },
  { code: 'COMP', label: '나스닥' },
];

/** The bar's index strip: the Korean indices, the Nasdaq and the won-dollar rate with their day's change. */
function IndexTicker() {
  const indices = useCached(caches.stocksIndices).data;
  const fx = useUsdKrw();
  return (
    <ul className="stocks-bar-ticker" aria-label="지수·환율">
      {TICKER.map(({ code, label }) => {
        const index = indices?.find((item) => item.code === code);
        return (
          <li key={code}>
            <span className="stocks-sub">{label}</span>
            <strong className="stocks-bar-ticker-value">{index?.value == null ? '—' : formatIndex(index.value)}</strong>
            {index?.error === null && <SignedChange change={null} rate={index.changeRate} />}
          </li>
        );
      })}
      <li>
        <span className="stocks-sub">원/달러</span>
        <strong className="stocks-bar-ticker-value">{fx.rate === null ? '—' : formatIndex(fx.rate)}</strong>
        {fx.changeRate !== null && <SignedChange change={null} rate={fx.changeRate} />}
      </li>
    </ul>
  );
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
    return (
      <span className="stock-live is-live stocks-bar-time">
        <span className="stocks-bar-time-label">실시간 · </span>{time}
      </span>
    );
  }
  const times = (quotes.data ?? []).map((q) => (q.at === null ? Number.NaN : Date.parse(q.at)));
  const latest = Math.max(...[...times, latestTick].filter(Number.isFinite));
  return Number.isFinite(latest) ? <span className="stocks-sub stocks-bar-time">시세 {quoteTimeLabel(latest)}</span> : null;
}
