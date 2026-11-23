import { useEffect, useState } from 'react';
import { getStockQuotes } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import type { EconomyIndicator, MarketIndexCode, StockQuote } from '../lib/model.ts';
import { economyNamesOf, formatEconomyPeriod, formatEconomyValue } from '../lib/markets.ts';
import { requestRefresh, trackRefreshTarget } from '../lib/refresh.ts';
import {
  formatIndex,
  formatPrice,
  formatSignedPrice,
  type HoldingRow,
  holdingRows,
  marketOf,
  portfolioTotals,
  toneOf,
} from '../lib/stocks.ts';
import { PageLayout } from '../layout/PageLayout.tsx';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus, formatTime } from '../widgets/CacheStatus.tsx';
import { Card, CardState } from '../widgets/Card.tsx';
import { ArrowChange } from './ArrowChange.tsx';
import { GradeBacktestCard } from './GradeBacktest.tsx';
import { MarketSchedule } from './MarketSchedule.tsx';
import { GradeCell, GradeDirection, GradeRanking, useGrades } from './Grades.tsx';
import { MarketWeatherPanel, Sparkline, Us10yCard } from './MarketWeather.tsx';
import { NewsCard } from './NewsCard.tsx';
import { RuleAlerts, RulesCard, useRuleChecks } from './Rules.tsx';
import { SentimentCard } from './SentimentCard.tsx';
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
const formatKrw = (value: number) => formatPrice(value, 'KRW');

/** Home tab (board 1): indices, holdings, watchlist ranking and the side cards; placement in layoutConfig.ts. */
export function StocksHome({ selected, onOpen }: { selected: string | null; onOpen(symbol: string): void }) {
  const economy = useCached(caches.economy);
  const indicators = economy.data ?? [];
  const names = economyNamesOf({}, indicators);
  const closingRate = indicators.find((indicator) => indicator.name === '원/달러 환율(종가)' &&
    indicator.value !== null && indicator.value > 0);

  useEffect(() => {
    const stop = trackRefreshTarget('economy', {});
    void requestRefresh('economy');
    return stop;
  }, []);

  return (
    <PageLayout
      page="stocksHome"
      cards={{
        weather: <MarketWeatherPanel />,
        indices: <IndexCards closingRate={closingRate} />,
        holdings: <HoldingsSummary selected={selected} onOpen={onOpen} />,
        ranking: <RankingCard selected={selected} onOpen={onOpen} />,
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
          <Card title="다가오는 일정" className="stocks-upcoming">
            <MarketSchedule days={30} limit={6} label="다가오는 일정" />
          </Card>
        ),
        rules: <RulesCard onOpen={onOpen} />,
        news: <NewsCard title="내 종목 뉴스" />,
        sentiment: <SentimentCard />,
      }}
    />
  );
}

/** Watchlist ranking: tracked symbols by grade with the distribution bar, or the editable watchlist. */
function RankingCard({ selected, onOpen }: { selected: string | null; onOpen(symbol: string): void }) {
  const [view, setView] = useState<'rank' | 'edit'>('rank');
  return (
    <Card
      title="관심 종목 순위"
      meta={<span className="stocks-sub">관심·보유 종목 안에서 상대 순위 · 매일 장 마감 후 갱신</span>}
      actions={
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

/** Index cards with three-month sparklines (domestic from Toss, US from KIS daily candles), the won-dollar rate and the US 10-year yield slot. */
function IndexCards({ closingRate }: { closingRate: EconomyIndicator | undefined }) {
  const indices = useCached(caches.stocksIndices);
  const usdKrw = useCached(caches.stocksPortfolio).data?.usdKrw ?? null;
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
                  <ArrowChange change={index.change} rate={index.changeRate} format={formatIndex} />
                  <Sparkline points={index.history.map(({ date, close }) => ({ date, value: close }))} what="종가" />
                  {index.at !== null && <span className="stocks-sub">{formatTime(Date.parse(index.at))}</span>}
                </>
              )}
            </li>
          );
        })}
        <li className="card card-tile stocks-index-card">
          <span className="stocks-index-name">원/달러</span>
          {usdKrw === null ? (
            closingRate?.value != null ? (
              <>
                <strong className="stocks-index-value">{RATE_KRW.format(closingRate.value)}</strong>
                <span className="stocks-sub">ECOS 종가 · {formatEconomyPeriod(closingRate.period)}</span>
              </>
            ) : <span className="card-note">환율 없음</span>
          ) : (
            <strong className="stocks-index-value">{RATE_KRW.format(usdKrw)}</strong>
          )}
        </li>
        <Us10yCard />
      </ul>
      <CacheStatus cached={indices} label="지수" />
    </section>
  );
}

type ExtraQuotes = { key: string; quotes: StockQuote[]; error: string | null };

/** Quotes for held symbols outside the watchlist, which the market refresh does not fetch. */
function useHoldingQuotes(symbols: readonly string[]): { quoteOf: ReadonlyMap<string, StockQuote>; error: string | null } {
  const cached = useCached(caches.stocksQuotes).data;
  const tick = useCached(caches.stocksIndices).fetchedAt;
  const [extra, setExtra] = useState<ExtraQuotes | null>(null);
  const known = new Set((cached ?? []).map((q) => q.symbol));
  const key = symbols.filter((s) => !known.has(s)).sort().join(',');

  useEffect(() => {
    if (key === '') return;
    void tick;
    let current = true;
    getStockQuotes(key.split(',')).then(
      (quotes) => { if (current) setExtra({ key, quotes, error: null }); },
      (err: unknown) => {
        if (current) setExtra({ key, quotes: [], error: err instanceof Error ? err.message : '시세를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [key, tick]);

  const own = extra?.key === key ? extra : null;
  return { quoteOf: new Map([...(cached ?? []), ...(own?.quotes ?? [])].map((q) => [q.symbol, q] as const)), error: own?.error ?? null };
}

/** Won change since the previous close over the rows; null unless every row has a quote change. */
function todayChange(rows: readonly HoldingRow[], usdKrw: number | null, quoteOf: ReadonlyMap<string, StockQuote>): number | null {
  if (rows.length === 0) return null;
  let sum = 0;
  for (const row of rows) {
    const change = quoteOf.get(row.symbol)?.change ?? null;
    const rate = row.currency === 'KRW' ? 1 : usdKrw;
    if (change === null || rate === null) return null;
    sum += row.quantity * change * rate;
  }
  return sum;
}

function HoldingsSummary({ selected, onOpen }: { selected: string | null; onOpen(symbol: string): void }) {
  const portfolio = useCached(caches.stocksPortfolio);
  const p = portfolio.data;
  const rows = p === null ? [] : holdingRows(p).filter((row) => row.quantity > 0);
  const { quoteOf, error: quoteError } = useHoldingQuotes(rows.map((row) => row.symbol));
  const { bySymbol: grades } = useGrades();
  const { checks } = useRuleChecks();
  const totals = p === null ? null : portfolioTotals(p);
  const complete = totals !== null && totals.unpriced === 0 && !totals.excludedUsd;
  const today = p === null || !complete ? null : todayChange(rows, p.usdKrw, quoteOf);
  const base = totals === null || today === null ? 0 : totals.value - today;

  return (
    <Card
      title="보유 종목"
      meta={
        <>
          {totals !== null && (
            <span className="stocks-sub">총평가 <strong className="stocks-total">{formatKrw(totals.value)}</strong></span>
          )}
          {today !== null && (
            <span className="stocks-today">
              오늘 <ArrowChange change={today} rate={base > 0 ? today / base * 100 : null} format={formatKrw} />
            </span>
          )}
        </>
      }
      actions={rows.length > 0 ? <span className="stocks-sub">종목 이름을 누르면 상세로 이동</span> : undefined}
    >
      <CacheStatus cached={portfolio} label="보유 자료" />
      {quoteError !== null && <p className="cache-error" role="status">관심 종목 밖 보유 종목의 시세를 가져오지 못했습니다: {quoteError}</p>}
      {p === null ? (
        <CardState kind="empty">아직 자료를 가져오지 않았습니다.</CardState>
      ) : rows.length === 0 ? (
        <CardState kind="empty">보유 종목이 없습니다.</CardState>
      ) : (
        <div className="stocks-table-wrap">
          <table className="stocks-table stocks-home-table">
            <thead>
              <tr>
                <th scope="col">종목</th>
                <th scope="col">현재가</th>
                <th scope="col">등락률</th>
                <th scope="col">평가손익</th>
                <th scope="col">비중</th>
                <th scope="col" className="is-left">등급</th>
                <th scope="col" className="is-left">변화·경고</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((row) => {
                const quote = quoteOf.get(row.symbol);
                const grade = grades?.get(row.symbol);
                const price = quote?.price ?? row.price;
                const weight = row.valueKrw === null || totals === null || totals.value <= 0
                  ? null
                  : row.valueKrw / totals.value * 100;
                return (
                  <tr
                    key={row.symbol}
                    className={row.symbol === selected ? 'is-selected' : undefined}
                    onClick={() => onOpen(row.symbol)}
                  >
                    <th scope="row">
                      <button type="button" className="stocks-row-pick" onClick={() => onOpen(row.symbol)}>
                        <span className="stocks-name">{row.name}</span>
                        <span className="stocks-sub">{row.symbol} · {quote?.market ?? marketOf(row.symbol)}</span>
                      </button>
                    </th>
                    <td>{price === null ? '—' : formatPrice(price, row.currency)}</td>
                    <td><ArrowChange change={quote?.change ?? null} rate={quote?.changeRate ?? null} /></td>
                    <td className={`stock-${toneOf(row.profitLoss)}`}>{formatSignedPrice(row.profitLoss, row.currency)}</td>
                    <td>
                      <span className="stocks-weight">
                        <span className="stocks-weight-bar" aria-hidden="true">
                          <span style={{ width: `${Math.min(100, weight ?? 0)}%` }} />
                        </span>
                        <span className="stocks-weight-value">{weight === null ? '—' : `${weight.toFixed(1)}%`}</span>
                      </span>
                    </td>
                    <td className="is-left"><GradeCell grade={grade} /></td>
                    <td className="is-left">
                      <span className="stocks-change-alerts">
                        {grade === undefined ? <span className="stocks-sub">—</span> : <GradeDirection grade={grade} />}
                        <RuleAlerts checks={checks} symbol={row.symbol} />
                      </span>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}
