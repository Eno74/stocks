import { useEffect, useState } from 'react';
import { getStockFx } from './api.ts';
import { getUsdKrwHistory } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import type { EconomyIndicator, RatePoint } from '../lib/model.ts';
import type { MarketIndexCode } from './model.ts';
import { economyNamesOf, formatEconomyPeriod, formatEconomyValue } from '../lib/economy.ts';
import { requestRefresh, trackRefreshTarget } from '../lib/refresh.ts';
import { formatIndex } from './stocks.ts';
import { regularSessionOpen } from './marketSchedule.ts';
import type { StockSub } from '../lib/route.ts';
import { LayoutStatus, PageLayout } from '../layout/PageLayout.tsx';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus, formatTime } from '../ui/CacheStatus.tsx';
import { Card, CardState } from '../ui/Card.tsx';
import { AlertSettingsCard } from './Alerts.tsx';
import { SignedChange } from './SignedChange.tsx';
import { GradeBacktestCard } from './GradeBacktest.tsx';
import { MarketSchedule } from './MarketSchedule.tsx';
import { GradeRanking } from './Grades.tsx';
import { MarketWeatherPanel, Sparkline, Us10yCard } from './MarketWeather.tsx';
import { NewsCard } from './NewsCard.tsx';
import { SentimentCard } from './SentimentCard.tsx';
import { ReturnsCard, useStockReturns } from './ReturnsCard.tsx';
import { HeatmapCard } from './HeatmapCard.tsx';
import { CorrelationCard } from './CorrelationCard.tsx';
import { InstitutionsCard } from './InstitutionsCard.tsx';
import { ThesesOverviewCard } from './Theses.tsx';
import { ThesisScorecardCard } from './ThesisScorecard.tsx';
import { WatchlistPanel } from './WatchlistPanel.tsx';

const INDEX_ORDER: readonly { code: MarketIndexCode; label: string }[] = [
  { code: 'KOSPI', label: '코스피' },
  { code: 'KOSDAQ', label: '코스닥' },
  { code: 'SPX', label: 'S&P 500' },
  { code: 'COMP', label: '나스닥' },
  { code: 'DJI', label: '다우존스' },
];

const INDEX_ERROR = {
  'not-configured': '증권사 Open API가 설정되지 않았습니다.',
  upstream: '가져오지 못했습니다.',
} as const;

const RATE_KRW = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 2, maximumFractionDigits: 2 });

export type HomeSectionId = 'today' | 'analysis';

/** The home tab's two sections under the market cards; `short` is the note on phones. */
export const HOME_SECTIONS: readonly { id: HomeSectionId; title: string; note: string; short: string }[] = [
  { id: 'today', title: '오늘', note: '장중에 보는 카드 · 정규장에는 이 구역이 먼저', short: '장중' },
  { id: 'analysis', title: '분석', note: '장 마감 후 갱신 · 천천히 보는 카드', short: '장 마감 후' },
];

const SECTION_PAGE = { today: 'stocksToday', analysis: 'stocksAnalysis' } as const;

export function homeSectionId(id: HomeSectionId): string {
  return `stocks-section-${id}`;
}

/**
 * Home tab: the market cards, then 오늘 and 분석; placement in layoutConfig.ts. 오늘 comes first
 * while a regular session is open, 분석 otherwise.
 */
export function StocksHome({ selected, onOpen }: { selected: string | null; onOpen(symbol: string, sub?: StockSub): void }) {
  const economy = useCached(caches.economy);
  const indicators = economy.data ?? [];
  const names = economyNamesOf(indicators);
  const closingRate = indicators.find((indicator) => indicator.name === '원/달러 환율(종가)' &&
    indicator.value !== null && indicator.value > 0);
  const returns = useStockReturns();

  useEffect(() => {
    const stop = trackRefreshTarget('economy');
    void requestRefresh('economy');
    return stop;
  }, []);

  const cards = {
    weather: <MarketWeatherPanel />,
    indices: <IndexCards closingRate={closingRate} />,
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
      <Card title="경제 지표 · 한국은행 ECOS">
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
      <Card title="다가오는 일정">
        <MarketSchedule days={30} limit={6} label="다가오는 일정" />
      </Card>
    ),
    alerts: <AlertSettingsCard onOpen={onOpen} />,
    news: <NewsCard title="내 종목 뉴스" />,
    sentiment: <SentimentCard />,
  };
  const sections = regularSessionOpen(new Date()) ? HOME_SECTIONS : [...HOME_SECTIONS].reverse();

  return (
    <>
      <PageLayout page="stocksHomeTop" cards={cards} />
      {sections.map((section) => (
        <section key={section.id} id={homeSectionId(section.id)} className="stocks-section" aria-labelledby={`${homeSectionId(section.id)}-h`}>
          <header className="stocks-section-head">
            <h2 id={`${homeSectionId(section.id)}-h`}>{section.title}</h2>
            <span className="stocks-sub stocks-section-note">{section.note}</span>
            <span className="stocks-sub stocks-section-short">{section.short}</span>
            <LayoutStatus page={SECTION_PAGE[section.id]} count />
          </header>
          <PageLayout page={SECTION_PAGE[section.id]} cards={cards} statusInHeader />
        </section>
      ))}
    </>
  );
}

/** Watchlist ranking: tracked symbols by grade with the distribution bar, or the editable watchlist. */
function RankingCard({ selected, onOpen }: { selected: string | null; onOpen(symbol: string): void }) {
  const [view, setView] = useState<'rank' | 'edit'>('rank');
  return (
    <Card
      title="관심 종목 순위"
      meta={<span className="stocks-sub">관심 종목 안에서 상대 순위 · 매일 장 마감 후 갱신</span>}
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

/** ECOS won-dollar closes of about three months for the rate card's line, read once per visit (ECOS updates daily). */
function useUsdKrwHistory(): { points: readonly RatePoint[]; failed: boolean } {
  const [state, setState] = useState<{ points: readonly RatePoint[]; failed: boolean }>({ points: [], failed: false });
  useEffect(() => {
    let current = true;
    getUsdKrwHistory().then(
      (points) => { if (current) setState({ points, failed: false }); },
      () => { if (current) setState((now) => ({ points: now.points, failed: true })); },
    );
    return () => { current = false; };
  }, []);
  return state;
}

/** The live Toss won-dollar rate, read again on every market refresh tick; null until known or without Toss. */
function useLiveUsdKrw(): number | null {
  const tick = useCached(caches.stocksIndices).fetchedAt;
  const [rate, setRate] = useState<number | null>(null);
  useEffect(() => {
    void tick;
    let current = true;
    // A failed read keeps the last rate; until one is known the card shows the ECOS close.
    getStockFx().then((fx) => { if (current) setRate(fx.usdKrw); }, () => {});
    return () => { current = false; };
  }, [tick]);
  return rate;
}

/** Index cards with three-month sparklines (domestic from Toss, US from KIS daily candles), the won-dollar rate (live Toss, else the ECOS close) with its ECOS line and the US 10-year yield slot. */
function IndexCards({ closingRate }: { closingRate: EconomyIndicator | undefined }) {
  const indices = useCached(caches.stocksIndices);
  const fx = useUsdKrwHistory();
  const liveRate = useLiveUsdKrw();
  const byCode = new Map((indices.data ?? []).map((index) => [index.code, index] as const));

  return (
    <section className="stocks-index-strip" aria-label="지수·환율·금리">
      <ul className="stocks-index-cards">
        {INDEX_ORDER.map(({ code, label }) => {
          const index = byCode.get(code);
          return (
            <li key={code} className="card card-tile stocks-index-card">
              <span className="stocks-index-name">{label}</span>
              {index === undefined ? (
                <span className="card-note">{indices.data === null ? '아직 자료를 가져오지 않았습니다.' : '자료 없음'}</span>
              ) : index.error !== null ? (
                <span className="card-note">{INDEX_ERROR[index.error]}</span>
              ) : (
                <>
                  <strong className="stocks-index-value">{index.value === null ? '—' : formatIndex(index.value)}</strong>
                  <SignedChange change={index.change} rate={index.changeRate} format={formatIndex} />
                  <Sparkline points={index.history.map(({ date, close }) => ({ date, value: close }))} what="종가" />
                  {index.at !== null && <span className="stocks-sub">{formatTime(Date.parse(index.at))}</span>}
                </>
              )}
            </li>
          );
        })}
        <li className="card card-tile stocks-index-card">
          <span className="stocks-index-name">원/달러</span>
          {liveRate !== null ? (
            <strong className="stocks-index-value">{RATE_KRW.format(liveRate)}</strong>
          ) : closingRate?.value != null ? (
            <>
              <strong className="stocks-index-value">{RATE_KRW.format(closingRate.value)}</strong>
              <span className="stocks-sub">ECOS 종가 · {formatEconomyPeriod(closingRate.period)}</span>
            </>
          ) : <span className="card-note">환율 없음</span>}
          <Sparkline points={fx.points} what="원/달러 환율 종가" />
          {fx.points.length > 1 ? (
            <span className="stocks-sub">최근 3개월</span>
          ) : fx.failed && <span className="stocks-sub">환율 추이를 가져오지 못했습니다</span>}
        </li>
        <Us10yCard />
      </ul>
      <CacheStatus cached={indices} label="지수" />
    </section>
  );
}
