import { type ReactNode, useEffect, useState } from 'react';
import { caches } from '../lib/cache.ts';
import { economyNamesOf, formatEconomyPeriod, formatEconomyValue } from '../lib/economy.ts';
import { requestRefresh, trackRefreshTarget } from '../lib/refresh.ts';
import { kstToday, marketEvents, regularSessionOpen } from './marketSchedule.ts';
import type { StockSub } from '../lib/route.ts';
import { LayoutStatus, PageLayout } from '../layout/PageLayout.tsx';
import { useRailColumn, Workspace } from '../layout/Workspace.tsx';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus } from '../ui/CacheStatus.tsx';
import { Card, CardState } from '../ui/Card.tsx';
import { AlertSettingsCard } from './Alerts.tsx';
import { GradeBacktestCard } from './GradeBacktest.tsx';
import { MarketSchedule } from './MarketSchedule.tsx';
import { GradeRanking } from './Grades.tsx';
import { MarketWeatherPanel } from './MarketWeather.tsx';
import { NewsCard } from './NewsCard.tsx';
import { SentimentCard } from './SentimentCard.tsx';
import { ReturnsCard, useStockReturns } from './ReturnsCard.tsx';
import { HeatmapCard } from './HeatmapCard.tsx';
import { CorrelationCard } from './CorrelationCard.tsx';
import { InstitutionsCard } from './InstitutionsCard.tsx';
import { ThesesOverviewCard } from './Theses.tsx';
import { ThesisScorecardCard } from './ThesisScorecard.tsx';
import { MorningCard, ThesisNearCard, useNearTheses, useThesisList } from './TodayCards.tsx';
import { WatchlistPanel } from './WatchlistPanel.tsx';

export type HomeSectionId = 'today' | 'analysis';

/** The home tab's two sections in the main column; `short` is the note on phones. */
export const HOME_SECTIONS: readonly { id: HomeSectionId; title: string; note: string; short: string }[] = [
  { id: 'today', title: '오늘', note: '장중에 보는 카드 · 정규장에는 이 구역이 먼저', short: '장중' },
  { id: 'analysis', title: '분석', note: '장 마감 후 갱신 · 접힌 카드는 요약만', short: '장 마감 후' },
];

const SECTION_PAGE = { today: 'stocksToday', analysis: 'stocksAnalysis' } as const;

export function homeSectionId(id: HomeSectionId): string {
  return `stocks-section-${id}`;
}

/**
 * Home tab: the watchlist rail, 오늘 and 분석 in the main column, and the market weather with the
 * morning summary on the right; placement in layoutConfig.ts. 오늘 comes first while a regular session
 * is open, 분석 otherwise. Below 900px (one column) the page reads 시장 날씨, 오늘, 아침 요약, then 분석.
 */
export function StocksHome({ rail, selected, onOpen }: { rail: ReactNode; selected: string | null; onOpen(symbol: string, sub?: StockSub): void }) {
  const railColumn = useRailColumn();
  const economy = useCached(caches.economy);
  const indicators = economy.data ?? [];
  const names = economyNamesOf(indicators);
  const returns = useStockReturns();
  const theses = useThesisList();
  const near = useNearTheses(theses);
  const events = useCached(caches.stocksEvents).data;
  const today = kstToday(new Date());
  const todayEvents = (events?.events ?? []).filter((e) => e.date === today).length + marketEvents(today, today).length;

  useEffect(() => {
    const stop = trackRefreshTarget('economy');
    void requestRefresh('economy');
    return stop;
  }, []);

  const cards = {
    weather: <MarketWeatherPanel />,
    ranking: <RankingCard selected={selected} onOpen={onOpen} />,
    heatmap: <HeatmapCard returns={returns} selected={selected} onOpen={onOpen} />,
    returns: <ReturnsCard state={returns} selected={selected} onOpen={onOpen} />,
    correlation: <CorrelationCard selected={selected} onOpen={onOpen} />,
    // A holder opens the symbol on its flows sub-tab.
    institutions: <InstitutionsCard selected={selected} onOpen={(symbol) => onOpen(symbol, 'flows')} />,
    theses: <ThesesOverviewCard selected={selected} onOpen={onOpen} />,
    scorecard: <ThesisScorecardCard />,
    backtest: <GradeBacktestCard />,
    economy: (
      <Card title="경제 지표 · 한국은행 ECOS" summary={names.length === 0 ? undefined : `${names.length}개 지표`}>
        <CacheStatus cached={economy} label="ECOS 경제 지표" />
        {economy.data === null && economy.error === null && <CardState kind="empty">아직 자료를 가져오지 않았습니다.</CardState>}
        <ul className="stocks-economy-list">
          {names.map((name) => {
            const indicator = indicators.find((row) => row.name === name);
            if (!indicator || indicator.name.includes('원/달러')) return null;
            return (
              <li key={name}>
                <span className="stocks-economy-name">{name}</span>
                <span className="stocks-economy-value">
                  <strong>{formatEconomyValue(indicator)}</strong>
                  <span className="stocks-sub">기준 {formatEconomyPeriod(indicator.period)}</span>
                </span>
              </li>
            );
          })}
        </ul>
      </Card>
    ),
    upcoming: (
      <Card title="다가오는 일정" meta={<span className="stocks-sub">관심 종목·시장 · 30일</span>} summary={`오늘 ${todayEvents}건`}>
        <MarketSchedule days={30} limit={6} label="다가오는 일정" />
      </Card>
    ),
    morning: <MorningCard near={near} />,
    alerts: <AlertSettingsCard onOpen={onOpen} />,
    near: <ThesisNearCard theses={theses} near={near} onOpen={onOpen} />,
    news: <NewsCard title="내 종목 뉴스" limit={6} />,
    sentiment: <SentimentCard />,
  };
  const section = (item: (typeof HOME_SECTIONS)[number]) => (
    <section key={item.id} id={homeSectionId(item.id)} className="stocks-section" aria-labelledby={`${homeSectionId(item.id)}-h`}>
      <header className="stocks-section-head">
        <h2 id={`${homeSectionId(item.id)}-h`}>{item.title}</h2>
        <span className="stocks-sub stocks-section-note">{item.note}</span>
        <span className="stocks-sub stocks-section-short">{item.short}</span>
        <LayoutStatus page={SECTION_PAGE[item.id]} count />
      </header>
      <PageLayout page={SECTION_PAGE[item.id]} cards={cards} statusInHeader />
    </section>
  );

  if (!railColumn) {
    // One column: the right column's cards split around 오늘. A card left out (null) does not apply in
    // that half, so each half shows, hides and lists only its own card.
    const [todaySection, analysisSection] = HOME_SECTIONS.map(section);
    return (
      <Workspace rail={null} aside={null}>
        <PageLayout page="stocksHomeAside" cards={{ ...cards, morning: null }} />
        {todaySection}
        <PageLayout page="stocksHomeAside" cards={{ ...cards, weather: null }} />
        {analysisSection}
      </Workspace>
    );
  }

  const sections = regularSessionOpen(new Date()) ? HOME_SECTIONS : [...HOME_SECTIONS].reverse();
  return (
    <Workspace rail={rail} aside={<PageLayout page="stocksHomeAside" cards={cards} />} asideFirst>
      {sections.map(section)}
    </Workspace>
  );
}

/** Watchlist ranking: tracked symbols by grade with the distribution bar, or the editable watchlist. */
function RankingCard({ selected, onOpen }: { selected: string | null; onOpen(symbol: string): void }) {
  const [view, setView] = useState<'rank' | 'edit'>('rank');
  const count = useCached(caches.stocksWatchlist).data?.length;
  return (
    <Card
      title="관심 종목 순위"
      meta={<span className="stocks-sub">관심 종목 안에서 상대 순위 · 매일 장 마감 후 갱신</span>}
      summary={count === undefined ? undefined : `${count}종목`}
      toolbar={
        /* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */
        <div className="stocks-segment" role="group" aria-label="보기">
          <button type="button" aria-pressed={view === 'rank'} onClick={() => setView('rank')}>등급순</button>
          <button type="button" aria-pressed={view === 'edit'} onClick={() => setView('edit')}>편집</button>
        </div>
      }
    >
      {view === 'rank' ? <GradeRanking selected={selected} onOpen={onOpen} /> : <WatchlistPanel selected={selected} onSelect={onOpen} />}
    </Card>
  );
}
