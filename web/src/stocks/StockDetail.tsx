import { type ReactNode, useEffect, useRef, useState } from 'react';
import { getStockFundamentals, getStockQuotes } from './api.ts';
import { caches } from '../lib/cache.ts';
import type {
  FundamentalField,
  StockCandle,
  StockCurrency,
  StockDisclosure,
  StockDisclosureKind,
  StockFundamentals,
  StockInterval,
  StockEvent,
  StockQuote,
} from './model.ts';
import { chartMarks, DEFAULT_DISCLOSURE_KINDS, periodReaching } from './disclosures.ts';
import { FUNDAMENTAL_STATS, type FundamentalCell, fundamentalCell, fundamentalsNote } from './fundamentals.ts';
import { loadStockCandles } from './stockCandles.ts';
import { atr, cloudPosition, ichimoku, isMaAligned, lastValue } from './stockIndicators.ts';
import { expectedRange, RANGE_HORIZON } from './expectedRange.ts';
import { RANGE_TOOLTIP, RangeCard } from './RangeCard.tsx';
import {
  CHART_PERIODS,
  currencyOf,
  formatPrice,
  formatRate,
  isMinuteInterval,
  MINUTE_LENGTH,
  MINUTE_PERIODS,
  marketOf,
  PERIOD_IDS,
  type PeriodId,
  periodIntervals,
} from './stocks.ts';
import { liveLabelOf, useLive, useLiveSymbols, withLiveCandle, withLiveTick } from './live.ts';
import { LayoutStatus, PageLayout } from '../layout/PageLayout.tsx';
import { PageTabPanel, PageTabs } from '../layout/PageTabs.tsx';
import { Workspace } from '../layout/Workspace.tsx';
import type { GridPageId } from '../lib/layoutConfig.ts';
import { type StockSub, stocksHash } from '../lib/route.ts';
import { addDays, addSessions, daysUntil, kstToday } from './marketSchedule.ts';
import { EVENT_WARNING_DAYS, eventWarning, sourceNotes, stockEventTitle, stockScheduleEvents } from './stockEvents.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus, formatTime } from '../ui/CacheStatus.tsx';
import { Card, CardState } from '../ui/Card.tsx';
import { SaveMessage, Toast } from '../ui/SaveStatus.tsx';
import { FlashPrice, LiveLabel } from './StockChange.tsx';
import { SignedChange } from './SignedChange.tsx';
import { ScheduleList } from './MarketSchedule.tsx';
import { GradeCard, GradeChip, useSymbolGrade } from './Grades.tsx';
import { FlowCard, useFlows } from './FlowCard.tsx';
import { NewsCard } from './NewsCard.tsx';
import { DisclosuresCard, useDisclosures } from './DisclosuresCard.tsx';
import { EarningsReactionCard } from './EarningsReactionCard.tsx';
import { EarningsSurpriseCard } from './EarningsSurpriseCard.tsx';
import { FilingDigestCard } from './FilingDigestCard.tsx';
import { InsiderTradesCard } from './InsiderTradesCard.tsx';
import { SymbolInstitutionsCard } from './InstitutionsCard.tsx';
import { OptionsCard } from './OptionsCard.tsx';
import { ForeignOwnershipCard, LendingCard } from './OwnershipCards.tsx';
import { ReportsCard } from './ReportsCard.tsx';
import { type ChartShow, StockChart } from './StockChart.tsx';
import { useWatchlistEditor } from './useWatchlistEditor.ts';
import { useValuation, ValuationCard } from './ValuationCard.tsx';
import { FinancialsCard, ValueSummaryCard } from './ValueCards.tsx';
import { DayQuoteCard, DayQuoteStrip, HoldersCard, PlansCard, TradesCard } from './StockAside.tsx';

const INTERVALS: readonly { id: StockInterval; label: string }[] = [
  { id: '1m', label: '1분' },
  { id: '5m', label: '5분' },
  { id: '15m', label: '15분' },
  { id: 'day', label: '일' },
  { id: 'week', label: '주' },
  { id: 'month', label: '월' },
];

const TOGGLES: readonly { id: keyof ChartShow; label: string }[] = [
  { id: 'ma', label: '이평선' },
  { id: 'cloud', label: '일목균형표' },
  { id: 'volume', label: '거래량' },
];

const CLOUD_TEXT = { above: '구름대 위', inside: '구름대 안', below: '구름대 아래' } as const;

const SUB_TABS: readonly { id: StockSub; label: string }[] = [
  { id: 'overview', label: '개요' },
  { id: 'earnings', label: '실적' },
  { id: 'value', label: '밸류' },
  { id: 'flows', label: '수급' },
  { id: 'filings', label: '공시·뉴스' },
];

const SUB_PAGE = {
  overview: 'stockOverview',
  earnings: 'stockEarnings',
  value: 'stockValue',
  flows: 'stockFlows',
  filings: 'stockFilings',
} as const satisfies Record<StockSub, GridPageId>;

const TIMING_SHORT = { pre: '장 전', post: '장 마감 후' } as const;

/** The filings sub-tab counts the filings of this many days, today included. */
const RECENT_FILING_DAYS = 7;

type FundamentalsState = { symbol: string; data: StockFundamentals | null; error: string | null };

type ChartState =
  | { kind: 'loading' }
  | { kind: 'done'; candles: StockCandle[] }
  | { kind: 'failed'; message: string };

function messageOf(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

/**
 * Candles of one symbol and interval (minute intervals over `days` trading dates); null interval
 * loads nothing. Refreshes on every tick.
 */
function useCandles(accountId: number, symbol: string | null, interval: StockInterval | null, days: number, tick: number | null): ChartState {
  const [state, setState] = useState<ChartState>({ kind: 'loading' });
  const loadedKey = useRef<string | null>(null);
  useEffect(() => {
    if (symbol === null || interval === null) return;
    void tick;
    let current = true;
    const key = `${accountId}|${symbol}|${interval}|${days}`;
    // A tick refresh keeps the drawn chart; only a new symbol, interval or range shows the loading text.
    if (loadedKey.current !== key) setState({ kind: 'loading' });
    loadedKey.current = key;
    loadStockCandles(accountId, symbol, interval, days).then(
      (candles) => { if (current) setState({ kind: 'done', candles }); },
      (err: unknown) => {
        if (current) setState({ kind: 'failed', message: messageOf(err, '차트를 가져오지 못했습니다.') });
      },
    );
    return () => { current = false; };
  }, [accountId, symbol, interval, days, tick]);
  return state;
}

/** Stored fundamentals of symbol, read again on every tick so a first collection shows up. */
function useFundamentals(symbol: string | null, tick: number | null): FundamentalsState | null {
  const [state, setState] = useState<FundamentalsState | null>(null);
  useEffect(() => {
    if (symbol === null) return;
    void tick;
    let current = true;
    getStockFundamentals(symbol).then(
      (data) => { if (current) setState({ symbol, data, error: null }); },
      (err: unknown) => {
        if (current) setState({ symbol, data: null, error: messageOf(err, '재무 지표를 가져오지 못했습니다.') });
      },
    );
    return () => { current = false; };
  }, [symbol, tick]);
  return state?.symbol === symbol ? state : null;
}

function StatValue({ cell }: { cell: FundamentalCell }) {
  return (
    <dd>
      {cell.text}
      {cell.reason !== null && <small className="stocks-stat-why">{cell.reason}</small>}
    </dd>
  );
}

/**
 * Stock tab: the watchlist rail; the symbol's header, the chart and the sub-tabs over the sub-tab's cards
 * in the main column; trades, today's range, theses with alerts and holders on the right (layoutConfig.ts).
 * State shared by the sub-tabs (chart period, filing kinds, the focused filing date) lives here, so it
 * stays while the sub-tabs and the symbol change.
 */
export function StockDetail({ accountId, symbol, sub, rail }: { accountId: number; symbol: string | null; sub: StockSub; rail: ReactNode }) {
  const quotes = useCached(caches.stocksQuotes);
  const cachedQuote = symbol === null ? undefined : quotes.data?.find((q) => q.symbol === symbol);
  const [ownQuote, setOwnQuote] = useState<{ symbol: string; quote: StockQuote | null; error: string | null } | null>(null);
  // A period allows a fixed set of intervals; picking a period switches to one it allows.
  const [periodId, setPeriodId] = useState<PeriodId>('3M');
  const [interval, setChartInterval] = useState<StockInterval>('day');
  const minuteDays = MINUTE_PERIODS.find((p) => p.id === periodId)?.days ?? 1;
  const [show, setShow] = useState<ChartShow>({ ma: true, cloud: false, volume: true });
  // Phones keep the minute intervals and 일목균형표 behind 더보기 so the chart's switches take two lines.
  const [chartMore, setChartMore] = useState(false);
  const editor = useWatchlistEditor();
  const gradeState = useSymbolGrade(symbol);
  const grade = gradeState.kind === 'done' ? gradeState.grade ?? undefined : undefined;
  // Each market refresh rewrites the indices cache, so its fetch time doubles as the refresh tick
  // for the symbol-specific requests below (a symbol outside the watchlist, and the chart).
  const tick = useCached(caches.stocksIndices).fetchedAt;
  const events = useCached(caches.stocksEvents).data;
  const disclosures = useDisclosures(symbol, tick);
  const [kinds, setKinds] = useState<ReadonlySet<StockDisclosureKind>>(DEFAULT_DISCLOSURE_KINDS);
  // The date a timeline entry pointed the chart at, for the symbol it belongs to.
  const [focus, setFocus] = useState<{ symbol: string; date: string } | null>(null);

  const needsQuote = symbol !== null && cachedQuote === undefined;
  useEffect(() => {
    if (!needsQuote || symbol === null) return;
    void tick;
    let current = true;
    getStockQuotes([symbol]).then(
      (list) => { if (current) setOwnQuote({ symbol, quote: list[0] ?? null, error: null }); },
      (err: unknown) => {
        if (current) setOwnQuote({ symbol, quote: null, error: messageOf(err, '시세를 가져오지 못했습니다.') });
      },
    );
    return () => { current = false; };
  }, [needsQuote, symbol, tick]);

  useLiveSymbols(symbol === null ? [] : [symbol]);
  const live = useLive();

  // Day candles always load: the 52-week range, the expected range and the signal chips use them.
  const day = useCandles(accountId, symbol, 'day', 1, tick);
  const other = useCandles(accountId, symbol, interval === 'day' ? null : interval, minuteDays, tick);
  const fundamentals = useFundamentals(symbol, tick);
  // The value and flows sub-tabs' cards share one answer each, read while their sub-tab is open.
  const valuation = useValuation(sub === 'value' ? symbol : null, tick);
  const flows = useFlows(sub === 'flows' ? symbol : null);
  // Set by a filing's date: scroll to the chart once it drew the newly picked period.
  const [chartPending, setChartPending] = useState(false);
  useEffect(() => {
    if (!chartPending) return;
    setChartPending(false);
    document.querySelector('.layout-slot[data-slot="chart"]')?.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
  }, [chartPending]);

  if (symbol === null) {
    return (
      <Workspace rail={rail} aside={null}>
        <Card>
          <CardState kind="empty">관심 종목에서 고르거나 검색창에서 종목을 찾으면 시세와 차트가 여기에 보입니다.</CardState>
        </Card>
      </Workspace>
    );
  }

  const own = ownQuote?.symbol === symbol ? ownQuote : null;
  const liveTick = live.ticks.get(symbol);
  const shownQuote = cachedQuote ?? own?.quote ?? null;
  const quote = shownQuote === null ? null : withLiveTick(shownQuote, liveTick);
  const liveLabel = liveLabelOf(live, symbol, Date.now());
  const currency = quote?.currency ?? currencyOf(symbol);
  const chart = interval === 'day' ? day : other;
  const period = CHART_PERIODS.find((p) => p.id === periodId);
  // The live tick extends the newest minute candle between server refreshes.
  const candles = chart.kind !== 'done'
    ? []
    : isMinuteInterval(interval) ? withLiveCandle(chart.candles, liveTick, MINUTE_LENGTH[interval], symbol) : chart.candles;
  const bars = isMinuteInterval(interval) ? candles.length : period?.bars[interval] ?? 0;
  const daily = day.kind === 'done' ? day.candles : null;
  const inWatchlist = editor.symbols.includes(symbol);
  // Earnings in the range window: from the symbol's schedule, which exists only for tracked symbols;
  // a symbol without any earnings date there is unknown rather than quiet.
  const market = marketOf(symbol);
  const lastDate = daily?.[daily.length - 1]?.date ?? null;
  const windowEnd = lastDate === null ? null : addSessions(lastDate, RANGE_HORIZON, market);
  const earningsDates = (inWatchlist ? events?.events ?? [] : [])
    .filter((e) => e.symbol === symbol && e.kind === 'earnings')
    .sort((a, b) => a.date.localeCompare(b.date));
  const nextEarnings = earningsDates.find((e) => lastDate !== null && windowEnd !== null && e.date > lastDate && e.date <= windowEnd) ?? null;
  const range = daily === null ? null : expectedRange(daily, market, earningsDates.length === 0 ? null : nextEarnings !== null);
  const name = quote?.name ?? symbol;
  const price = (value: number) => formatPrice(value, currency);
  const statsLatest = fundamentals?.data?.latest ?? null;
  const cell = (field: FundamentalField): FundamentalCell =>
    fundamentals?.error ? { text: 'N/A', reason: '불러오기 실패' } : fundamentalCell(fundamentals?.data ?? null, field);

  function pickPeriod(id: PeriodId) {
    setPeriodId(id);
    const allowed = periodIntervals(id);
    if (!allowed.includes(interval)) setChartInterval(allowed[0] ?? 'day');
  }

  const today = kstToday(new Date());
  const marks = disclosures?.kind === 'done' ? chartMarks(disclosures.data.items, kinds, today) : [];
  const focusDate = focus?.symbol === symbol ? focus.date : null;

  const toggleKind = (kind: StockDisclosureKind) => setKinds((current) => {
    const next = new Set(current);
    if (!next.delete(kind)) next.add(kind);
    return next;
  });

  // Points the chart at a filing's date, widening the period when the shown bars start after it;
  // the same entry again lets go. The chart sits over every sub-tab, so the page only scrolls to it.
  const focusOn = (item: StockDisclosure) => {
    if (focusDate === item.date) {
      setFocus(null);
      return;
    }
    setFocus({ symbol, date: item.date });
    const shownStart = candles[Math.max(0, candles.length - bars)]?.date;
    if (isMinuteInterval(interval) || shownStart === undefined || item.date < shownStart) {
      const target = lastDate === null ? null : periodReaching(lastDate, item.date);
      if (target !== null) pickPeriod(target);
    }
    setChartPending(true);
  };

  const allowedIntervals = periodIntervals(periodId);

  const upcomingEarnings = earningsDates.find((e) => e.date >= today) ?? null;
  const earningsDays = upcomingEarnings === null ? null : daysUntil(today, upcomingEarnings.date);
  const earningsText = upcomingEarnings === null || earningsDays === null
    ? '—'
    : `D-${earningsDays}${upcomingEarnings.timing === null ? '' : ` ${TIMING_SHORT[upcomingEarnings.timing]}`}${upcomingEarnings.estimated ? ' (예상)' : ''}`;
  const recentFilings = disclosures?.kind === 'done'
    ? disclosures.data.items.filter((item) => !item.estimated && item.date <= today && daysUntil(item.date, today) < RECENT_FILING_DAYS).length
    : 0;
  const badges: Partial<Record<StockSub, ReactNode>> = {
    earnings: <EventBadge events={inWatchlist ? events?.events ?? [] : []} symbol={symbol} today={today} />,
    filings: recentFilings > 0 && (
      <span className="page-tab-badge" title={`최근 ${RECENT_FILING_DAYS}일 공시 ${recentFilings}건`}>{recentFilings}</span>
    ),
  };

  return (
    <Workspace
      rail={rail}
      aside={
        <PageLayout
          page="stockAside"
          cards={{
            trades: <TradesCard symbol={symbol} currency={currency} />,
            quote: <DayQuoteCard symbol={symbol} quote={quote} daily={daily} currency={currency} loading={own === null && cachedQuote === undefined} />,
            plans: <PlansCard key={symbol} symbol={symbol} price={quote?.price ?? null} currency={currency} />,
            holders: <HoldersCard symbol={symbol} tick={tick} />,
          }}
        />
      }
    >
      <Card className="stocks-head" aria-labelledby="stocks-quote-h">
        <div className="stocks-head-main">
          <div className="stocks-head-name">
            <div className="stocks-head-title">
              <h2 id="stocks-quote-h">{name}</h2>
              {editor.known && (
                <button
                  type="button"
                  className="pill pill-quiet stocks-star"
                  aria-pressed={inWatchlist}
                  aria-label={inWatchlist ? `${name} 관심 종목에서 빼기` : `${name} 관심 종목에 추가`}
                  title={inWatchlist ? '관심 종목에서 빼기' : '관심 종목에 추가'}
                  disabled={editor.saving}
                  onClick={() => void editor.commit(
                    inWatchlist ? editor.symbols.filter((s) => s !== symbol) : [...editor.symbols, symbol],
                  )}
                >
                  {inWatchlist ? '★' : '☆'}
                </button>
              )}
            </div>
            <span className="stocks-sub">{symbol} · {quote?.market ?? market}</span>
          </div>
          <div className="stocks-head-quote">
            {quote !== null ? (
              <>
                <strong className="stocks-quote-price"><FlashPrice value={quote.price}>{price(quote.price)}</FlashPrice></strong>
                <SignedChange change={quote.change} rate={quote.changeRate} format={price} />
                {liveLabel !== null
                  ? <LiveLabel label={liveLabel} />
                  : quote.at !== null && <span className="stock-live">{formatTime(Date.parse(quote.at))} 기준</span>}
              </>
            ) : own?.error ? (
              <CardState kind="error">{own.error}</CardState>
            ) : own !== null ? (
              <CardState kind="empty">시세 없음</CardState>
            ) : (
              <CardState kind="loading">시세를 불러오는 중입니다…</CardState>
            )}
          </div>
          <div className="stocks-head-grade">
            {grade === undefined
              ? <span className="stocks-badge is-quiet">등급 없음</span>
              : <GradeChip grade={grade.grade} named strong={grade.strong} />}
          </div>
          <dl className="stocks-head-stats" title={statsLatest === null ? undefined : fundamentalsNote(statsLatest)}>
            {FUNDAMENTAL_STATS.map(({ field, label }) => (
              <div key={field}><dt>{label}</dt><StatValue cell={cell(field)} /></div>
            ))}
            <div>
              <dt>다음 실적</dt>
              <dd
                className={earningsDays !== null && earningsDays <= EVENT_WARNING_DAYS ? 'is-soon' : undefined}
                title={upcomingEarnings === null ? undefined : `${stockEventTitle(upcomingEarnings)} · ${upcomingEarnings.date}`}
              >
                {earningsText}
              </dd>
            </div>
          </dl>
          {earningsDays !== null && <span className="stocks-head-next">D-{earningsDays} 실적</span>}
          {quote !== null && <DayQuoteStrip symbol={symbol} quote={quote} daily={daily} currency={currency} />}
        </div>
      </Card>
      <PageLayout
        page="stockChart"
        cards={{
          chart: (
            <Card
              title="차트"
              className={chartMore ? 'stocks-chart-card is-more' : 'stocks-chart-card'}
              meta={<span className="stocks-sub">{periodId} · {INTERVALS.find((item) => item.id === interval)?.label}</span>}
              summary={quote === null ? undefined : `${price(quote.price)} ${formatRate(quote.changeRate)}`}
              toolbar={
                <>
                  {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */}
                  <div className="stocks-segment" role="group" aria-label="기간">
                    {PERIOD_IDS.map((id) => (
                      <button key={id} type="button" aria-pressed={periodId === id} onClick={() => pickPeriod(id)}>
                        {id}
                      </button>
                    ))}
                  </div>
                  {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */}
                  <div className="stocks-segment" role="group" aria-label="봉 간격">
                    {INTERVALS.map((item) => (
                      <button
                        key={item.id}
                        type="button"
                        className={isMinuteInterval(item.id) ? 'is-extra' : undefined}
                        aria-pressed={interval === item.id}
                        disabled={!allowedIntervals.includes(item.id)}
                        title={allowedIntervals.includes(item.id) ? undefined : `${periodId} 기간에는 쓸 수 없는 간격입니다`}
                        onClick={() => setChartInterval(item.id)}
                      >
                        {item.label}
                      </button>
                    ))}
                  </div>
                </>
              }
              actions={
                <>
                  {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */}
                  <div className="stocks-chart-toggles" role="group" aria-label="보조 지표">
                    {TOGGLES.map((item) => (
                      <button
                        key={item.id}
                        type="button"
                        className={`stocks-toggle-chip is-${item.id}${item.id === 'cloud' ? ' is-extra' : ''}`}
                        aria-pressed={show[item.id]}
                        onClick={() => setShow((current) => ({ ...current, [item.id]: !current[item.id] }))}
                      >
                        {item.label}
                      </button>
                    ))}
                  </div>
                  <button type="button" className="stocks-toggle-chip stocks-chart-more" aria-expanded={chartMore}
                    onClick={() => setChartMore((open) => !open)}>
                    {chartMore ? '접기' : '더보기'}
                  </button>
                </>
              }
            >
              {chart.kind === 'loading' && <CardState kind="loading">차트를 불러오는 중입니다…</CardState>}
              {chart.kind === 'failed' && <CardState kind="error">{chart.message}</CardState>}
              {chart.kind === 'done' && chart.candles.length === 0 && <CardState kind="empty">표시할 시세가 없습니다.</CardState>}
              {chart.kind === 'done' && chart.candles.length > 0 && (
                <StockChart
                  candles={candles}
                  bars={bars}
                  interval={interval}
                  currency={currency}
                  range={isMinuteInterval(interval) ? null : range}
                  show={show}
                  marks={marks}
                  focus={focusDate}
                />
              )}
              {daily !== null && <SignalChips daily={daily} currency={currency} />}
            </Card>
          ),
        }}
      />
      <div className="stocks-subtabs-row">
        <PageTabs
          name="stock-sub"
          label="종목 화면"
          className="stocks-subtabs"
          current={sub}
          tabs={SUB_TABS.map((item) => ({ ...item, hash: stocksHash('stock', symbol, item.id), badge: badges[item.id] }))}
        />
        <LayoutStatus page={SUB_PAGE[sub]} count={false} />
      </div>
      <PageTabPanel name="stock-sub" current={sub}>
        <PageLayout
          page={SUB_PAGE[sub]}
          statusInHeader
          cards={{
            flow: <FlowCard state={flows} />,
            reports: <ReportsCard symbol={symbol} price={quote?.price ?? null} currency={currency} />,
            news: <NewsCard symbol={symbol} title="뉴스" />,
            disclosures: (
              <DisclosuresCard
                symbol={symbol}
                state={disclosures}
                kinds={kinds}
                onToggle={toggleKind}
                focus={focusDate}
                onFocus={focusOn}
                today={today}
              />
            ),
            reaction: <EarningsReactionCard symbol={symbol} tick={tick} />,
            surprise: <EarningsSurpriseCard symbol={symbol} tick={tick} />,
            valuation: <ValuationCard state={valuation} />,
            summary: <ValueSummaryCard valuation={valuation} fundamentals={fundamentals?.data ?? null} factors={grade?.factors ?? null} />,
            financials: <FinancialsCard state={valuation} />,
            digest: <FilingDigestCard symbol={symbol} tick={tick} />,
            insiders: <InsiderTradesCard key={symbol} symbol={symbol} tick={tick} />,
            // US symbols have 13F holders and options; domestic ones foreign ownership and the lending balance.
            institutions: market === 'US' ? <SymbolInstitutionsCard symbol={symbol} /> : null,
            options: market === 'US' ? <OptionsCard symbol={symbol} tick={tick} /> : null,
            foreign: market === 'KR' ? <ForeignOwnershipCard state={flows} /> : null,
            lending: market === 'KR' ? <LendingCard state={flows} /> : null,
            grade: <GradeCard symbol={symbol} state={gradeState} />,
            range: (
              <Card
                title="1개월 예상 범위"
                meta={
                  <span className="stocks-sub stocks-fan-hint" title={RANGE_TOOLTIP}>
                    {RANGE_HORIZON}거래일 뒤 종가 · 추정 <span aria-hidden="true">ⓘ</span>
                  </span>
                }
              >
                {range !== null ? (
                  <RangeCard
                    range={range}
                    current={quote?.price ?? range.close}
                    currency={currency}
                    earnings={nextEarnings}
                  />
                ) : day.kind === 'loading' ? (
                  <CardState kind="loading">불러오는 중입니다…</CardState>
                ) : day.kind === 'failed' ? (
                  <CardState kind="error">{day.message}</CardState>
                ) : (
                  <CardState kind="empty">일봉이 61개보다 적어 계산할 수 없습니다.</CardState>
                )}
              </Card>
            ),
            events: (
              <Card title="이 종목 일정" summary={upcomingEarnings === null ? undefined : `실적 ${earningsText}`}>
                <SymbolEvents symbol={symbol} />
              </Card>
            ),
          }}
        />
      </PageTabPanel>
      {editor.saving && <Toast>관심 종목을 서버에 저장하는 중입니다…</Toast>}
      <SaveMessage state={editor.state} />
    </Workspace>
  );
}

/** Short D-day mark of the symbol's nearest earnings, dividend or lock-up date within two weeks, for the earnings sub-tab. */
function EventBadge({ events, symbol, today }: { events: readonly StockEvent[]; symbol: string; today: string }) {
  const warning = eventWarning(events, symbol, today);
  if (warning === null) return null;
  return (
    <span className="page-tab-badge is-warning" title={`${stockEventTitle(warning.event)} ${warning.label}`}>
      D-{daysUntil(today, warning.event.date)}
    </span>
  );
}

/** This symbol's upcoming earnings, dividend and lock-up dates. */
function SymbolEvents({ symbol }: { symbol: string }) {
  const cached = useCached(caches.stocksEvents);
  const watchlist = useCached(caches.stocksWatchlist).data ?? [];
  const today = kstToday(new Date());
  const rows = stockScheduleEvents((cached.data?.events ?? []).filter((e) => e.symbol === symbol), today, addDays(today, 400));
  const notes = sourceNotes((cached.data?.sources ?? []).filter((s) =>
    marketOf(symbol) === 'KR' ? s.id === 'dart' || s.id === 'datagokr' : s.id !== 'dart' && s.id !== 'datagokr'));
  if (!watchlist.includes(symbol)) {
    return <p className="card-note">관심 종목의 일정만 모읍니다. ☆로 관심 종목에 넣으면 다음 갱신 때 보입니다.</p>;
  }
  return (
    <>
      <CacheStatus cached={cached} label="종목 일정" />
      {rows.length > 0 ? (
        <ScheduleList events={rows} today={today} label="이 종목 일정" />
      ) : (
        <CardState kind="empty">{cached.data === null ? '아직 일정을 가져오지 않았습니다.' : '예정된 일정이 없습니다.'}</CardState>
      )}
      {notes.map((note) => <p key={note} className="stocks-sub">{note}</p>)}
    </>
  );
}

/** Short-term chart signals from daily candles; a chip is left out when history is too short. */
function SignalChips({ daily, currency }: { daily: StockCandle[]; currency: StockCurrency }) {
  const aligned = isMaAligned(daily);
  const cloud = cloudPosition(daily);
  const lines = ichimoku(daily);
  const tenkan = lastValue(lines.tenkan);
  const kijun = lastValue(lines.kijun);
  const range = atr(daily);
  const close = daily[daily.length - 1]?.close ?? null;
  let cross = '';
  if (tenkan !== null && kijun !== null && tenkan !== kijun) cross = tenkan > kijun ? ' · 전환선 > 기준선' : ' · 전환선 < 기준선';

  return (
    <div className="stocks-signals">
      {aligned !== null && (
        <span className="stocks-signal">{aligned ? '이평선 정배열 (5 > 20 > 60)' : '이평선 정배열 아님 (5 > 20 > 60 아님)'}</span>
      )}
      {cloud !== null && <span className="stocks-signal">{CLOUD_TEXT[cloud]}{cross}</span>}
      {range !== null && close !== null && close > 0 && (
        <span className="stocks-signal">
          ATR(14) {formatPrice(range, currency)} · 하루 평균 {(range / close * 100).toFixed(1)}%
        </span>
      )}
      <span className="stocks-sub">차트 신호는 단기 참고용이에요. 일봉 기준입니다.</span>
    </div>
  );
}
