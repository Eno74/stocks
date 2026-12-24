import { Fragment, type ReactNode } from 'react';
import { caches } from '../lib/cache.ts';
import { kstToday, marketEvents, regularSessionOpen } from './marketSchedule.ts';
import { type StockSub, stocksHash } from '../lib/route.ts';
import { Grid } from '../layout/Grid.tsx';
import { useRailColumn, Workspace } from '../layout/Workspace.tsx';
import { useCached } from '../lib/useCached.ts';
import { Card } from '../ui/Card.tsx';
import { AlertSettingsCard } from './Alerts.tsx';
import { GradeBacktestCard } from './GradeBacktest.tsx';
import { UPCOMING_DAYS, UpcomingSchedule } from './MarketSchedule.tsx';
import { MarketWeatherPanel } from './MarketWeather.tsx';
import { NewsCard } from './NewsCard.tsx';
import { SentimentCard } from './SentimentCard.tsx';
import { ReturnsCard, useStockReturns } from './ReturnsCard.tsx';
import { HeatmapCard } from './HeatmapCard.tsx';
import {
  CreditCard,
  DollarCard,
  EtfFlowsCard,
  FuturesCard,
  MarketInvestorsCard,
  ProgramTradingCard,
  useMarketFlows,
} from './MarketFlowsCards.tsx';
import { CorrelationCard } from './CorrelationCard.tsx';
import { InstitutionsCard } from './InstitutionsCard.tsx';
import { ThesesOverviewCard } from './Theses.tsx';
import { ThesisScorecardCard } from './ThesisScorecard.tsx';
import { MorningCard, RecentFilingsCard, useNearTheses, useRecentFilings, useThesisList } from './TodayCards.tsx';
import { TradingHomeCard } from './TradingHomeCard.tsx';

export type HomeSectionId = 'today' | 'analysis' | 'flows';

type HomeSection = { id: HomeSectionId; title: string; note: string; short: string };

/** The home tab's first two sections in the main column, which swap places; `short` is the note on phones. */
const HOME_SECTIONS: readonly HomeSection[] = [
  { id: 'today', title: '오늘', note: '장중에 바뀌는 것, 정규장에는 이 구역이 먼저', short: '장중' },
  { id: 'analysis', title: '분석', note: '장 마감 후 다시 계산, 접힌 카드는 핵심 수치만', short: '장 마감 후' },
];

/** The market's supply and demand, always last: context only, the grades and auto-trading read none of it. */
const FLOWS_SECTION: HomeSection = {
  id: 'flows', title: '수급', note: '시장 전체의 돈 흐름, 보기만 하고 등급·자동투자에 쓰지 않음', short: '보기만',
};

function homeSectionId(id: HomeSectionId): string {
  return `stocks-section-${id}`;
}

/**
 * Home tab: the morning summary beside the market weather, then 오늘 and 분석 in the main column, and the
 * watchlist rail with the week's new filings on the right, each in a fixed grid. 오늘 comes first
 * while a regular session is open, 분석 otherwise. Below 900px (one column, the rail a drawer) 오늘 always
 * comes first and the new filings follow it.
 */
export function StocksHome({ rail, selected, onOpen }: { rail: ReactNode; selected: string | null; onOpen(symbol: string, sub?: StockSub): void }) {
  const railColumn = useRailColumn();
  const returns = useStockReturns();
  const theses = useThesisList();
  const near = useNearTheses(theses);
  const recent = useRecentFilings();
  const events = useCached(caches.stocksEvents).data;
  // marketEvents (today's count here, 아침 요약's line) reads the exchanges' days from it.
  useCached(caches.stocksCalendar);
  const today = kstToday(new Date());
  const todayEvents = (events?.events ?? []).filter((e) => e.date === today).length + marketEvents(today, today).length;
  const flows = useMarketFlows();

  const grids: Record<HomeSectionId, ReactNode> = {
    // The auto-trading state across, the treemap beside the upcoming list, then news beside the alerts.
    // In a column narrower than 600px every card takes the full width in this order.
    today: (
      <Grid
        rows={[
          [{ size: 'F', cards: { trading: <TradingHomeCard /> } }],
          [
            { size: 'L', cards: { heatmap: <HeatmapCard returns={returns} selected={selected} onOpen={onOpen} /> } },
            {
              size: 'S',
              cards: {
                upcoming: (
                  <Card
                    title="다가오는 일정"
                    meta={
                      <>
                        <span className="stocks-sub">{UPCOMING_DAYS}일 안, 굵은 선은 관심 종목</span>
                        <a className="card-meta-link" href={stocksHash('schedule')}>장기 일정 보기</a>
                      </>
                    }
                    summary={`오늘 ${todayEvents}건`}
                  >
                    <UpcomingSchedule />
                  </Card>
                ),
              },
            },
          ],
          [
            { size: 'M', cards: { news: <NewsCard title="내 종목 뉴스" limit={5} feed /> } },
            { size: 'M', cards: { alerts: <AlertSettingsCard onOpen={onOpen} /> } },
          ],
        ]}
      />
    ),
    // One ledger: every analysis card starts folded to a row with its key figure and opens in place.
    analysis: (
      <Grid
        folded
        rows={[[{
          size: 'F',
          cards: {
            scorecard: <ThesisScorecardCard />,
            // A holder opens the symbol on its flows sub-tab.
            institutions: <InstitutionsCard selected={selected} onOpen={(symbol) => onOpen(symbol, 'flows')} />,
            correlation: <CorrelationCard selected={selected} onOpen={onOpen} />,
            returns: <ReturnsCard state={returns} selected={selected} onOpen={onOpen} />,
            backtest: <GradeBacktestCard />,
            sentiment: <SentimentCard />,
            theses: <ThesesOverviewCard selected={selected} onOpen={onOpen} />,
          },
        }]]}
      />
    ),
    // Investors beside program trading, the futures beside credit, then the dollar beside the ETF flows.
    flows: (
      <Grid
        rows={[
          [
            { size: 'M', cards: { investors: <MarketInvestorsCard state={flows} /> } },
            { size: 'M', cards: { program: <ProgramTradingCard state={flows} /> } },
          ],
          [
            { size: 'M', cards: { futures: <FuturesCard state={flows} /> } },
            { size: 'M', cards: { credit: <CreditCard state={flows} /> } },
          ],
          [
            { size: 'M', cards: { dollar: <DollarCard state={flows} /> } },
            { size: 'M', cards: { etfFlows: <EtfFlowsCard state={flows} /> } },
          ],
        ]}
      />
    ),
  };
  const section = (item: HomeSection) => (
    <section key={item.id} id={homeSectionId(item.id)} className="stocks-section" aria-labelledby={`${homeSectionId(item.id)}-h`}>
      <header className="stocks-section-head">
        <h2 id={`${homeSectionId(item.id)}-h`}>{item.title}</h2>
        <span className="stocks-sub stocks-section-note">{item.note}</span>
        <span className="stocks-sub stocks-section-short">{item.short}</span>
      </header>
      {grids[item.id]}
    </section>
  );

  const sections = [...(!railColumn || regularSessionOpen(new Date()) ? HOME_SECTIONS : [...HOME_SECTIONS].reverse()), FLOWS_SECTION];
  const filings = <RecentFilingsCard recent={recent} />;
  const railFilings = <RecentFilingsCard recent={recent} limit={3} />;
  return (
    <Workspace
      // The watchlist rail over the week's new filings and reports. Below 900px the rail is the drawer the
      // top bar's list button opens and the filings follow the first section in the main column.
      rail={rail == null ? null : <Grid rows={[[{ size: 'F', cards: { watchlist: rail } }], [{ size: 'F', cards: { filings: railFilings } }]]} />}
      railEnd
      aside={null}
    >
      <div className="stocks-lead">
        {/* The morning summary beside the market weather; in a column narrower than 600px the weather follows it. */}
        <Grid
          rows={[[
            { size: 'L', cards: { morning: <MorningCard near={near} recent={recent} returns={returns !== null && 'rows' in returns ? returns.rows : null} /> } },
            { size: 'S', cards: { weather: <MarketWeatherPanel /> } },
          ]]}
        />
      </div>
      {sections.map((item, i) => (
        <Fragment key={item.id}>
          {section(item)}
          {/* Without the rail column the new filings follow the first section. */}
          {rail == null && i === 0 && filings}
        </Fragment>
      ))}
    </Workspace>
  );
}
