import { useEffect, useRef, useState } from 'react';
import { Drawer } from '../layout/Drawer.tsx';
import { Grid } from '../layout/Grid.tsx';
import { PageMenu } from '../layout/PageMenu.tsx';
import { PageShell } from '../layout/PageShell.tsx';
import { useRailColumn } from '../layout/Workspace.tsx';
import { caches } from '../lib/cache.ts';
import { type RefreshTarget, requestRefresh, trackRefreshTarget } from '../lib/refresh.ts';
import {
  filingsHash,
  HOME_HASH,
  pushHash,
  type StockSub,
  type StocksTab,
  stocksHash,
  stocksViewOf,
  tradingHash,
  useShownHash,
} from '../lib/route.ts';
import { signOut, useActiveAccount } from '../lib/session.ts';
import { useCached } from '../lib/useCached.ts';
import { Card } from '../ui/Card.tsx';
import { AccountTaxScreen } from './AccountTaxScreen.tsx';
import { FilingsScreen } from './FilingsScreen.tsx';
import { HaltButton } from '../ui/HaltButton.tsx';
import { LoginPanel } from '../ui/LoginPanel.tsx';
import { HOME_ALERTS_ID, RungAlertsLink } from './Alerts.tsx';
import { ThemeButton } from '../ui/ThemeButton.tsx';
import { MarketHours } from './MarketHours.tsx';
import { MarketSchedule } from './MarketSchedule.tsx';
import { MarketStrip } from './MarketStrip.tsx';
import { StockDetail } from './StockDetail.tsx';
import { StockSearch } from './StockSearch.tsx';
import { StocksHome } from './StocksHome.tsx';
import { TradingPanel } from './TradingPanel.tsx';
import { TradingScreen } from './TradingScreen.tsx';
import { WatchRail } from './WatchRail.tsx';
import { WeeklyReviewScreen } from './WeeklyReview.tsx';

const MENU: readonly { id: StocksTab; label: string }[] = [
  { id: 'home', label: '홈' },
  { id: 'stock', label: '종목 분석' },
  { id: 'filings', label: '공시·리포트' },
  { id: 'schedule', label: '시장 일정' },
  { id: 'review', label: '주간 회고' },
  { id: 'tax', label: '계좌 세금' },
];

const TARGETS: readonly RefreshTarget[] = [
  'stocksMarket', 'stocksEvents', 'stocksWeather', 'stocksGrades', 'stocksFigures',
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

/** Schedule tab (one card). */
export function StocksScheduleLayout() {
  return (
    <Grid rows={[[{ size: 'F', cards: { schedule: <Card title="일정"><MarketSchedule days={400} label="일정" /></Card> } }]]} />
  );
}

/**
 * The page: the top bar (menu, search, theme, 긴급 정지), the market strip, then home, one symbol's
 * detail, the filings and reports, the schedule, the weekly reviews or the trading record (the strip
 * links its screens). Each view (each sub-tab of the stock view, each entry of the filings view) is its
 * own hash (lib/route.ts), so a link opens it directly and the browser's back button walks back through them.
 */
export function StocksPage() {
  const { session, account } = useActiveAccount();
  const hash = useShownHash();
  const view = stocksViewOf(hash);
  const { tab, symbol: shownSymbol, sub } = view;
  // The last symbol opened stays picked on the other views and is where 종목 분석 returns, on the
  // sub-tab last shown there. 공시·리포트 returns to that symbol too, or to the whole watchlist when it
  // was last shown on it.
  const [selected, setSelected] = useState<string | null>(shownSymbol);
  if (shownSymbol !== null && shownSymbol !== selected) setSelected(shownSymbol);
  const [selectedSub, setSelectedSub] = useState<StockSub>(sub);
  if (tab === 'stock' && sub !== selectedSub) setSelectedSub(sub);
  const [filingsAll, setFilingsAll] = useState(false);
  const shownAll = tab === 'filings' ? shownSymbol === null : tab === 'stock' ? false : filingsAll;
  if (shownAll !== filingsAll) setFilingsAll(shownAll);
  // The date the filings view asked the stock view's chart to show, until the chart takes it.
  const [chartAt, setChartAt] = useState<{ symbol: string; date: string } | null>(null);
  // Phones fold the search into a button in the bar.
  const [searching, setSearching] = useState(false);
  const searchBox = useRef<HTMLElement>(null);
  const searchToggle = useRef<HTMLButtonElement>(null);
  // Bumped to focus the search box once it is shown (a phone shows it only after the press).
  const [searchFocus, setSearchFocus] = useState(0);
  const focusSearch = () => {
    setSearching(true);
    setSearchFocus((count) => count + 1);
  };
  useEffect(() => {
    if (searchFocus > 0) searchBox.current?.querySelector('input')?.focus();
  }, [searchFocus]);
  // "/" anywhere outside a text field and an open dialog jumps to the search.
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== '/' || event.metaKey || event.ctrlKey || event.altKey || event.isComposing) return;
      const target = event.target as HTMLElement | null;
      if (target?.closest('input, textarea, select, [contenteditable="true"]') || document.querySelector('dialog[open]')) return;
      if (searchBox.current === null) return;
      event.preventDefault();
      setSearching(true);
      setSearchFocus((count) => count + 1);
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, []);
  // Below 900px the watchlist rail is a drawer the bar's list button opens. It belongs to the view it was
  // opened on, so picking a symbol or going back closes it.
  const railColumn = useRailColumn();
  const [drawerHash, setDrawerHash] = useState<string | null>(null);
  const hasRail = account !== null && (tab === 'home' || tab === 'stock');
  const drawer = drawerHash === hash && hasRail && !railColumn;
  // A screen widened past 900px shows the rail in its column instead; narrowing it again keeps it closed.
  if (drawerHash !== null && railColumn) setDrawerHash(null);
  const fallback = useDefaultSymbol();
  useStocksRefresh();
  // Each press of the top bar's rung-alert count asks for the home 알림 card once home shows.
  const [alertsAsk, setAlertsAsk] = useState(0);
  const alertsTaken = useRef(0);
  useEffect(() => {
    if (alertsAsk === alertsTaken.current || tab !== 'home') return;
    alertsTaken.current = alertsAsk;
    const card = document.getElementById(HOME_ALERTS_ID);
    if (card === null) return;
    card.focus({ preventScroll: true });
    const reveal = () => card.scrollIntoView({ block: 'start' });
    reveal();
    // Cards above it may still be loading and push it down: follow them for a moment, until the owner scrolls.
    const growing = new ResizeObserver(reveal);
    growing.observe(document.body);
    const stop = () => growing.disconnect();
    const timer = setTimeout(stop, 2000);
    const owner = { once: true, passive: true } as const;
    for (const type of ['wheel', 'touchstart', 'keydown']) addEventListener(type, stop, owner);
    return () => {
      stop();
      clearTimeout(timer);
      for (const type of ['wheel', 'touchstart', 'keydown']) removeEventListener(type, stop);
    };
  }, [alertsAsk, tab]);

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
      selected={tab === 'stock' ? symbol : null}
      note={railNote}
      // Another symbol keeps the stock tab's sub-tab on screen.
      onOpen={(next) => openSymbol(next, tab === 'stock' ? sub : 'overview')}
    />
  ) : null;

  // The stock view opens from its top, where the chart is, rather than where the filings list was scrolled.
  function openChartAt(next: string, date: string) {
    setChartAt({ symbol: next, date });
    pushHash(stocksHash('stock', next));
    window.scrollTo({ top: 0 });
  }

  const menuSymbol = selected ?? fallback;
  const menuHash: Record<StocksTab, string> = {
    home: HOME_HASH,
    stock: stocksHash('stock', menuSymbol, selectedSub),
    filings: filingsHash(filingsAll ? null : selected),
    schedule: stocksHash('schedule'),
    review: stocksHash('review'),
    tax: stocksHash('tax'),
    trading: tradingHash(view.trading),
  };

  const bar = account === null ? null : (
    <>
      {hasRail && !railColumn && (
        <button type="button" className="pill pill-quiet top-icon" aria-label="관심 종목 열기" aria-haspopup="dialog"
          aria-expanded={drawer} onClick={() => setDrawerHash(hash)}>
          <svg viewBox="0 0 16 16" aria-hidden="true">
            <path d="M6 4h8M6 8h8M6 12h8" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
            <circle cx="2.5" cy="4" r="1" fill="currentColor" />
            <circle cx="2.5" cy="8" r="1" fill="currentColor" />
            <circle cx="2.5" cy="12" r="1" fill="currentColor" />
          </svg>
        </button>
      )}
      <h1 className="top-mark">
        <a href={HOME_HASH}>
          <svg viewBox="0 0 18 20" aria-hidden="true">
            <path d="M4 1v18M13 3v15" stroke="currentColor" strokeWidth="1.4" />
            <rect x="1" y="5" width="6" height="9" fill="var(--up)" />
            <rect x="10" y="8" width="6" height="7" fill="var(--dn)" />
          </svg>
          주식
        </a>
      </h1>
      <PageMenu label="주 메뉴" current={tab} items={MENU.map((item) => ({ ...item, hash: menuHash[item.id] }))} />
      <search id="top-search" ref={searchBox} className={searching ? 'top-search is-open' : 'top-search'}
        onKeyDown={(event) => {
          // A second Escape (the first empties the box) closes the phone's search and goes back to its button.
          if (event.key !== 'Escape' || !searching || (event.target as HTMLInputElement).value !== '') return;
          setSearching(false);
          searchToggle.current?.focus();
        }}>
        <StockSearch onPick={(result) => openSymbol(result.symbol)} action="보기" clearOnPick placeholder="종목 이름이나 코드" hint="/" />
        <svg className="top-search-icon" viewBox="0 0 14 14" aria-hidden="true">
          <circle cx="6" cy="6" r="4.5" fill="none" stroke="currentColor" strokeWidth="1.4" />
          <path d="m9.5 9.5 3 3" stroke="currentColor" strokeWidth="1.4" />
        </svg>
      </search>
      <div className="top-tools">
        <button type="button" ref={searchToggle} className="pill pill-quiet top-icon top-search-toggle" aria-expanded={searching}
          aria-controls="top-search" aria-label="종목 검색" onClick={() => (searching ? setSearching(false) : focusSearch())}>
          <svg viewBox="0 0 14 14" aria-hidden="true">
            <circle cx="6" cy="6" r="4.5" fill="none" stroke="currentColor" strokeWidth="1.4" />
            <path d="m9.5 9.5 3 3" stroke="currentColor" strokeWidth="1.4" />
          </svg>
        </button>
        <RungAlertsLink href={HOME_HASH} onOpen={() => setAlertsAsk((count) => count + 1)} />
        <ThemeButton />
        <HaltButton />
        <button type="button" className="pill pill-quiet" title={account.email} onClick={() => void signOut()}>
          <svg viewBox="0 0 14 14" aria-hidden="true">
            <path d="M8.5 2.5h-5v9h5M6 7h6.5M10.5 4.8 12.7 7l-2.2 2.2" fill="none" stroke="currentColor" strokeWidth="1.3" strokeLinejoin="round" />
          </svg>
          <span className="pill-label">로그아웃</span>
        </button>
      </div>
    </>
  );

  return (
    <PageShell className="stocks" bar={bar} strip={<><MarketStrip /><MarketHours /></>}>
      {account === null ? (
        <LoginPanel session={session} />
      ) : (
        <>
          {tab === 'home' && <StocksHome rail={railColumn ? rail : null} selected={symbol} onOpen={openSymbol} />}
          {tab === 'stock' && (
            <StockDetail key={account.id} accountId={account.id} symbol={symbol} sub={sub} rail={railColumn ? rail : null}
              chartAt={chartAt} onChartAtTaken={() => setChartAt(null)} />
          )}
          {tab === 'filings' && <FilingsScreen key={account.id} scope={shownSymbol} item={view.item} onChartAt={openChartAt} />}
          {tab === 'schedule' && <StocksScheduleLayout />}
          {tab === 'review' && <WeeklyReviewScreen />}
          {tab === 'tax' && <AccountTaxScreen />}
          {tab === 'trading' && <TradingScreen sub={view.trading} />}
          {drawer && <Drawer label="관심 종목" onClose={() => setDrawerHash(null)}>{rail}</Drawer>}
          <TradingPanel />
        </>
      )}
    </PageShell>
  );
}
