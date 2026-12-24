import { type ReactNode, useEffect, useState } from 'react';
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
  StockQuote,
} from './model.ts';
import { chartMarks, DEFAULT_DISCLOSURE_KINDS, periodReaching } from './disclosures.ts';
import { type FundamentalCell, fundamentalCell, fundamentalsBasis, fundamentalsNote } from './fundamentals.ts';
import { loadStockCandles } from './stockCandles.ts';
import { atr, cloudPosition, ichimoku, isMaAligned, lastValue } from './stockIndicators.ts';
import { expectedRange, RANGE_HORIZON } from './expectedRange.ts';
import { RANGE_TOOLTIP, RangeCard } from './RangeCard.tsx';
import {
  CHART_PERIODS,
  currencyOf,
  formatPrice,
  isMinuteInterval,
  MINUTE_LENGTH,
  MINUTE_PERIODS,
  marketOf,
  PERIOD_IDS,
  type PeriodId,
  periodIntervals,
} from './stocks.ts';
import { liveLabelOf, useLive, useLiveSymbols, withLiveCandle, withLiveTick } from './live.ts';
import { Grid, type Place } from '../layout/Grid.tsx';
import { PageTabPanel, PageTabs } from '../layout/PageTabs.tsx';
import { Workspace } from '../layout/Workspace.tsx';
import { filingsHash, type StockSub, stocksHash } from '../lib/route.ts';
import { addDays, addSessions, daysUntil, kstToday } from './marketSchedule.ts';
import { eventWarning, sourceNotes, stockEventTitle, stockScheduleEvents } from './stockEvents.ts';
import { formatFlowAmount } from './flows.ts';
import { gradeText, gradeTitle } from './grades.ts';
import { useCached } from '../lib/useCached.ts';
import type { TradingBookId, TradingFill } from '../lib/model.ts';
import { getTradingFills } from '../lib/trading.ts';
import { BOOK_NAME, TRADE_PATH } from './tradeMarks.ts';
import { CacheStatus } from '../ui/CacheStatus.tsx';
import { Card, CardState } from '../ui/Card.tsx';
import { SaveMessage, Toast } from '../ui/SaveStatus.tsx';
import { ScheduleList } from './MarketSchedule.tsx';
import { GradeCard, useSymbolGrade } from './Grades.tsx';
import { EtfPremiumCard, hasEtfCard, useEtfPremium } from './EtfPremiumCard.tsx';
import { FlowCard, useFlows } from './FlowCard.tsx';
import { NewsCard } from './NewsCard.tsx';
import { DisclosuresCard, useDisclosures } from './DisclosuresCard.tsx';
import { EarningsReactionCard } from './EarningsReactionCard.tsx';
import { EarningsSurpriseCard } from './EarningsSurpriseCard.tsx';
import { FilingDigestCard } from './FilingDigestCard.tsx';
import { InsiderTradesCard } from './InsiderTradesCard.tsx';
import { SymbolInstitutionsCard } from './InstitutionsCard.tsx';
import { OptionsCard } from './OptionsCard.tsx';
import { ForeignOwnershipCard, LendingCard, MarginCard, ShortPositionCard } from './OwnershipCards.tsx';
import { ReportsCard } from './ReportsCard.tsx';
import { type ChartShow, StockChart } from './StockChart.tsx';
import { useWatchlistEditor } from './useWatchlistEditor.ts';
import { useValuation, ValuationCard } from './ValuationCard.tsx';
import { FinancialsCard, ValueSummaryCard } from './ValueCards.tsx';
import { DayQuoteCard, HoldersCard, PlansCard, TradesCard, useHolders } from './StockAside.tsx';
import { plainPrice, StockHead } from './StockHead.tsx';

const INTERVALS: readonly { id: StockInterval; label: string }[] = [
  { id: '1m', label: '1분' },
  { id: '5m', label: '5분' },
  { id: '15m', label: '15분' },
  { id: 'day', label: '일' },
  { id: 'week', label: '주' },
  { id: 'month', label: '월' },
];

const PERIOD_LABEL: Readonly<Record<PeriodId, string>> = {
  '1D': '1일',
  '5D': '5일',
  '1M': '1개월',
  '3M': '3개월',
  '6M': '6개월',
  '1Y': '1년',
  '3Y': '3년',
};

/** What the chart draws: its overlays and panes, the filing and fill marks and the one-month range cone. */
type ChartToggles = ChartShow & { marks: boolean; trades: boolean; range: boolean };

const TOGGLES: readonly { id: keyof ChartToggles; label: string; extra?: boolean }[] = [
  { id: 'ma', label: '이동평균' },
  { id: 'cloud', label: '일목', extra: true },
  { id: 'volume', label: '거래량' },
  { id: 'rsi', label: 'RSI' },
  { id: 'marks', label: '공시·실적 표시' },
  { id: 'trades', label: '매수·매도 표시' },
  { id: 'range', label: '1개월 범위', extra: true },
];

/** Drawing tools: shown where they will live; drawing and saving come in a later step. */
const DRAW_TOOLS: readonly { id: string; label: string; path: string }[] = [
  { id: 'trend', label: '추세선', path: 'm2.5 13.5 11-11M2.5 13.5h.01M13.5 2.5h.01' },
  { id: 'level', label: '수평선', path: 'M1.5 8h13' },
  { id: 'note', label: '메모', path: 'M3 2.5h10v8l-3 3H3zM5.5 6h5M5.5 8.5h3' },
];

const CLOUD_TEXT = { above: '구름대 위', inside: '구름대 안', below: '구름대 아래' } as const;

const SUB_TABS: readonly { id: StockSub; label: string }[] = [
  { id: 'overview', label: '개요' },
  { id: 'earnings', label: '실적' },
  { id: 'value', label: '밸류' },
  { id: 'flows', label: '수급' },
  { id: 'filings', label: '공시·리포트' },
];

type SubCards = Readonly<Record<
  | 'grade' | 'etf' | 'range' | 'events' | 'reaction' | 'surprise' | 'valuation' | 'reports' | 'summary' | 'financials' | 'flow' | 'insiders'
  | 'institutions' | 'options' | 'foreign' | 'lending' | 'margin' | 'shortPosition' | 'disclosures' | 'digest' | 'news',
  ReactNode
>>;

/** Each sub-tab's cards in rows of the page grid. */
function subRows(c: SubCards): Record<StockSub, Place[][]> {
  return {
    // The grade with its factor bars (and an ETF's premium under it) beside the range and the symbol's
    // dates, all in the first view.
    overview: [[{ size: 'M', cards: { grade: c.grade, etf: c.etf } }, { size: 'M', cards: { range: c.range, events: c.events } }]],
    earnings: [[{ size: 'L', cards: { reaction: c.reaction } }, { size: 'S', cards: { surprise: c.surprise, events: c.events } }]],
    value: [
      [{ size: 'L', cards: { valuation: c.valuation } }, { size: 'S', cards: { summary: c.summary } }],
      [{ size: 'F', cards: { financials: c.financials } }],
    ],
    flows: [
      [{ size: 'M', cards: { flow: c.flow } }, { size: 'M', cards: { insiders: c.insiders } }],
      // US symbols: 13F holders and options. A Korean symbol has neither, so this row goes away and the
      // foreign ownership and lending row below (domestic only) takes its place.
      [{ size: 'M', cards: { institutions: c.institutions } }, { size: 'M', cards: { options: c.options } }],
      [{ size: 'M', cards: { foreign: c.foreign } }, { size: 'M', cards: { lending: c.lending } }],
      // Domestic only: margin loans beside the reported short position.
      [{ size: 'M', cards: { margin: c.margin } }, { size: 'M', cards: { shortPosition: c.shortPosition } }],
    ],
    // Filings and the brokers' reports: the timeline and its AI summary, then the consensus moves beside news.
    filings: [
      [{ size: 'L', cards: { disclosures: c.disclosures } }, { size: 'S', cards: { digest: c.digest } }],
      [{ size: 'M', cards: { reports: c.reports } }, { size: 'M', cards: { news: c.news } }],
    ],
  };
}

/** 12월 30일 from 2026-12-30. */
function monthDay(date: string): string {
  return `${Number(date.slice(5, 7))}월 ${Number(date.slice(8, 10))}일`;
}

/**
 * The key figure under a sub-tab's label; an empty one (still loading) keeps its line. `more` follows
 * the text where there is room (not on phones).
 */
function TabNote({ text, more, title, soon = false }: { text: string; more?: string; title?: string; soon?: boolean }) {
  return (
    <small className={soon ? 'page-tab-note is-soon' : 'page-tab-note'} title={title}>
      {text}
      {more !== undefined && <span className="page-tab-note-more">{more}</span>}
    </small>
  );
}

/** The filings sub-tab counts the filings of this many days, today included. */
const RECENT_FILING_DAYS = 7;

type FundamentalsState = { symbol: string; data: StockFundamentals | null; error: string | null };

type ChartState =
  | { kind: 'loading' }
  | { kind: 'done'; key: string; candles: StockCandle[] }
  | { kind: 'failed'; key: string; message: string };

const LOADING: ChartState = { kind: 'loading' };

function messageOf(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

/**
 * Candles of one symbol and interval (minute intervals over `days` trading dates); null interval
 * loads nothing. Refreshes on every tick: a refresh keeps the drawn chart, while another symbol, interval
 * or range is loading until its own candles arrive (never the previous ones).
 */
function useCandles(accountId: number, symbol: string | null, interval: StockInterval | null, days: number, tick: number | null): ChartState {
  const [state, setState] = useState<ChartState>(LOADING);
  const key = symbol === null || interval === null ? null : `${accountId}|${symbol}|${interval}|${days}`;
  useEffect(() => {
    if (key === null || symbol === null || interval === null) return;
    void tick;
    let current = true;
    loadStockCandles(accountId, symbol, interval, days).then(
      (candles) => { if (current) setState({ kind: 'done', key, candles }); },
      (err: unknown) => {
        if (current) setState({ kind: 'failed', key, message: messageOf(err, '차트를 가져오지 못했습니다.') });
      },
    );
    return () => { current = false; };
  }, [accountId, symbol, interval, days, tick, key]);
  return state.kind !== 'loading' && state.key === key ? state : LOADING;
}

/**
 * The paper books' fills of symbol for the chart's marks, read again on every tick. Empty while loading and when the
 * read fails: the marks are an extra and their absence breaks nothing.
 */
function useTradingFills(symbol: string | null, tick: number | null): readonly TradingFill[] {
  const [state, setState] = useState<{ symbol: string; fills: readonly TradingFill[] } | null>(null);
  useEffect(() => {
    if (symbol === null) return;
    void tick;
    let current = true;
    getTradingFills(symbol).then(
      (data) => { if (current) setState({ symbol, fills: data.fills }); },
      () => { if (current) setState({ symbol, fills: [] }); },
    );
    return () => { current = false; };
  }, [symbol, tick]);
  return state?.symbol === symbol ? state.fills : NO_FILLS;
}

const NO_FILLS: readonly TradingFill[] = [];
const BOTH_BOOKS: ReadonlySet<TradingBookId> = new Set(['A', 'B']);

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

/**
 * Stock tab: the watchlist rail; the symbol's header, the chart and the sub-tabs over the sub-tab's cards
 * in the main column; trades, today's range, theses with alerts and holders on the right.
 * State shared by the sub-tabs (chart period, filing kinds, the focused filing date) lives here, so it
 * stays while the sub-tabs and the symbol change.
 */
export function StockDetail({ accountId, symbol, sub, rail, chartAt, onChartAtTaken }: {
  accountId: number;
  symbol: string | null;
  sub: StockSub;
  rail: ReactNode;
  /** A date the filings tab asked the chart to show; taken once this symbol is open. */
  chartAt: { symbol: string; date: string } | null;
  onChartAtTaken(): void;
}) {
  const quotes = useCached(caches.stocksQuotes);
  const cachedQuote = symbol === null ? undefined : quotes.data?.find((q) => q.symbol === symbol);
  const [ownQuote, setOwnQuote] = useState<{ symbol: string; quote: StockQuote | null; error: string | null } | null>(null);
  // A period allows a fixed set of intervals; picking a period switches to one it allows.
  const [periodId, setPeriodId] = useState<PeriodId>('3M');
  const [interval, setChartInterval] = useState<StockInterval>('day');
  const minuteDays = MINUTE_PERIODS.find((p) => p.id === periodId)?.days ?? 1;
  const [show, setShow] = useState<ChartToggles>({ ma: true, cloud: false, volume: true, rsi: true, marks: true, trades: true, range: true });
  // The paper books whose fills the chart marks; the switch shows only while both have fills of the symbol.
  const [books, setBooks] = useState<ReadonlySet<TradingBookId>>(BOTH_BOOKS);
  const [large, setLarge] = useState(false);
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
  const fills = useTradingFills(symbol, tick);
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
  // The value sub-tab's cards share one answer, read while that sub-tab is open.
  const valuation = useValuation(sub === 'value' ? symbol : null, tick);
  // The flows feed the flows sub-tab, its key figure and the right column's foreign ownership.
  const flows = useFlows(symbol);
  const holders = useHolders(symbol, tick);
  // A domestic ETF's premium beside its grade (only a KRX listing can be one); a stock's answer has none
  // and gets no card.
  const etfPremium = useEtfPremium(symbol !== null && marketOf(symbol) === 'KR' ? symbol : null, tick);
  // The price alert form of the right column, opened by its own button or the header's 알림 추가.
  const [alertFormFor, setAlertFormFor] = useState<string | null>(null);
  const [alertPending, setAlertPending] = useState(false);
  useEffect(() => {
    if (!alertPending) return;
    setAlertPending(false);
    const input = document.querySelector<HTMLInputElement>('.stocks-plans .stocks-alert-form input');
    const target = input ?? document.querySelector('.layout-slot[data-slot="plans"]');
    target?.scrollIntoView({ block: 'center', behavior: 'smooth' });
    input?.focus({ preventScroll: true });
  }, [alertPending]);
  // Set by a filing's date: scroll to the chart once it drew the newly picked period.
  const [chartPending, setChartPending] = useState(false);
  useEffect(() => {
    if (!chartPending) return;
    setChartPending(false);
    document.querySelector('.layout-slot[data-slot="chart"]')?.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
  }, [chartPending]);
  // 차트에서 이 날짜 보기 of the filings tab: daily bars over a period reaching back to the date (at least the
  // default three months), the date pointed at, and the chart brought into view.
  useEffect(() => {
    if (chartAt === null || chartAt.symbol !== symbol) return;
    onChartAtTaken();
    const reach = periodReaching(kstToday(new Date()), chartAt.date);
    const index = Math.max(
      reach === null ? CHART_PERIODS.length - 1 : CHART_PERIODS.findIndex((p) => p.id === reach),
      CHART_PERIODS.findIndex((p) => p.id === '3M'),
    );
    const period = CHART_PERIODS[index]?.id ?? '3M';
    const allowed = periodIntervals(period);
    setPeriodId(period);
    setChartInterval(allowed.includes('day') ? 'day' : allowed[0] ?? 'day');
    setFocus(chartAt);
    setChartPending(true);
  }, [chartAt, symbol, onChartAtTaken]);
  // Set by 공시 읽기 in the chart's tooltip: scroll to the focused filing once the filings sub-tab shows it.
  const [filingPending, setFilingPending] = useState(false);
  useEffect(() => {
    if (!filingPending || sub !== 'filings') return;
    setFilingPending(false);
    const target = document.querySelector('.stocks-disclosure.is-focused') ?? document.querySelector('.layout-slot[data-slot="disclosures"]');
    target?.scrollIntoView({ block: 'center', behavior: 'smooth' });
  }, [filingPending, sub]);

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
  const statsLatest = fundamentals?.data?.latest ?? null;
  const statsBasis = statsLatest === null ? null : fundamentalsBasis(statsLatest);
  const cell = (field: FundamentalField): FundamentalCell =>
    fundamentals?.error ? { text: 'N/A', reason: '불러오기 실패' } : fundamentalCell(fundamentals?.data ?? null, field);

  function pickPeriod(id: PeriodId) {
    setPeriodId(id);
    const allowed = periodIntervals(id);
    if (!allowed.includes(interval)) setChartInterval(allowed[0] ?? 'day');
  }

  const today = kstToday(new Date());
  const marks = show.marks && disclosures?.kind === 'done' ? chartMarks(disclosures.data.items, kinds, today) : [];
  const fillBooks = new Set(fills.map((f) => f.book));
  const shownFills = show.trades ? fills.filter((f) => books.has(f.book)) : NO_FILLS;
  const toggleBook = (book: TradingBookId) => setBooks((current) => {
    const next = new Set(current);
    if (!next.delete(book)) next.add(book);
    return next;
  });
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

  // The tooltip's 공시 읽기 opens the filings sub-tab at the bar's filings.
  const openFilings = (date: string) => {
    setFocus({ symbol, date });
    setFilingPending(true);
  };
  // The last price is compared with the close before it: the previous day bar, or the quote's previous
  // close over minute bars; week and month bars have no such line.
  const reference = isMinuteInterval(interval)
    ? quote?.previousClose ?? null
    : interval === 'day' ? candles[candles.length - 2]?.close ?? null : null;

  const upcomingEarnings = earningsDates.find((e) => e.date >= today) ?? null;
  const earningsDays = upcomingEarnings === null ? null : daysUntil(today, upcomingEarnings.date);
  const earningsText = upcomingEarnings === null || earningsDays === null
    ? '—'
    : `D-${earningsDays}${upcomingEarnings.estimated ? ' (예상)' : ''}`;
  const filed = disclosures?.kind === 'done' ? disclosures.data.items.filter((item) => !item.estimated && item.date <= today) : [];
  const recentFilings = filed.filter((item) => daysUntil(item.date, today) < RECENT_FILING_DAYS).length;
  const lastFiled = filed.reduce<string | null>((last, item) => (last === null || item.date > last ? item.date : last), null);
  const warning = eventWarning(inWatchlist ? events?.events ?? [] : [], symbol, today);
  const figure = (field: FundamentalField) => {
    const { text } = cell(field);
    return /\d/.test(text) || text === '적자' ? text : null;
  };
  const flowData = flows?.kind === 'done' ? flows.data : null;
  const foreign5 = flowData?.investors[0]?.foreign;
  const foreignRate = flowData?.foreignRates.at(-1)?.rate;
  const institutions = holders.institutions !== null && 'data' in holders.institutions ? holders.institutions.data : null;
  // Each sub-tab's key figure under its label, so the tab row reads as a summary of the symbol.
  const notes: Record<StockSub, ReactNode> = {
    overview: (
      <TabNote
        title={`${gradeTitle(grade)}과 ${RANGE_HORIZON}거래일 뒤 종가의 80% 예상 범위`}
        text={[
          grade !== undefined ? `등급 ${gradeText(grade.grade)}` : gradeState.kind === 'loading' ? null : '등급 없음',
          range === null ? null : `범위 ${plainPrice(range.low, currency)}~${plainPrice(range.high, currency)}`,
        ].filter(Boolean).join(', ')}
      />
    ),
    earnings: warning !== null ? (
      <TabNote
        soon
        title={`${stockEventTitle(warning.event)} · ${warning.event.date}`}
        text={warning.label}
        more={warning.event.kind === 'earnings'
          ? `, ${monthDay(warning.event.date)}${warning.event.estimated ? ' 예상' : ''}`
          : undefined}
      />
    ) : (
      <TabNote
        text={upcomingEarnings !== null
          ? `다음 실적 ${monthDay(upcomingEarnings.date)}${upcomingEarnings.estimated ? ' 예상' : ''}`
          : inWatchlist ? '예정된 실적 없음' : '일정은 관심 종목만'}
      />
    ),
    value: (
      <TabNote
        title={statsBasis === null ? undefined : `PER ${statsBasis.per}, PBR ${statsBasis.pbr} 기준`}
        text={[
          figure('per') === null ? null : `PER ${figure('per')}(${statsBasis?.per})`,
          figure('pbr') === null ? null : `PBR ${figure('pbr')}`,
        ].filter(Boolean).join(', ') || (fundamentals === null ? '' : '멀티플 없음')}
      />
    ),
    flows: (
      <TabNote
        text={market === 'KR'
          ? foreign5 !== undefined ? `외국인 5일 ${formatFlowAmount(foreign5)}`
            : foreignRate !== undefined ? `외국인 보유 ${foreignRate.toFixed(1)}%`
            : flows === null ? '' : '수급 자료 없음'
          : [
            institutions?.configured ? `13F ${holders.holderRows.length}곳` : null,
            holders.recent === null ? null : `내부자 ${holders.recent.length}건`,
          ].filter(Boolean).join(', ')}
      />
    ),
    filings: (
      <TabNote
        title={recentFilings > 0 ? `최근 ${RECENT_FILING_DAYS}일 공시 ${recentFilings}건` : undefined}
        text={recentFilings > 0 ? `${RECENT_FILING_DAYS}일 공시 ${recentFilings}건`
          : lastFiled !== null ? `마지막 공시 ${monthDay(lastFiled)}`
          : disclosures?.kind === 'done' ? '공시 없음' : ''}
      />
    ),
  };
  const alertAdding = alertFormFor === symbol;
  const openAlertForm = (open: boolean) => setAlertFormFor(open ? symbol : null);

  return (
    <Workspace
      rail={rail}
      aside={
        // Today's range, live trades, the symbol's theses and alerts, then who holds and trades it. Below
        // 1280px these follow the sub-tab's cards; phones show today's range in the stock header instead.
        <Grid
          phoneHidden={['quote']}
          rows={[[{
            size: 'F',
            cards: {
              quote: <DayQuoteCard symbol={symbol} quote={quote} daily={daily} currency={currency} loading={own === null && cachedQuote === undefined} />,
              trades: <TradesCard symbol={symbol} currency={currency} />,
              plans: (
                <PlansCard
                  key={symbol}
                  symbol={symbol}
                  price={quote?.price ?? null}
                  currency={currency}
                  addingAlert={alertAdding}
                  onAddingAlert={openAlertForm}
                />
              ),
              holders: <HoldersCard symbol={symbol} holders={holders} flows={flows} />,
            },
          }]]}
        />
      }
    >
      <Card className="stocks-head" aria-labelledby="stocks-quote-h">
        <StockHead
          symbol={symbol}
          market={market}
          name={name}
          quote={quote}
          quoteError={own?.error ?? null}
          quoteLoading={own === null && cachedQuote === undefined}
          liveLabel={liveLabel}
          currency={currency}
          daily={daily}
          cell={cell}
          statsNote={statsLatest === null ? undefined : fundamentalsNote(statsLatest)}
          basis={statsBasis}
          grade={grade}
          earnings={upcomingEarnings === null || earningsDays === null ? null : { event: upcomingEarnings, days: earningsDays }}
          actions={
            <>
              {editor.known && (
                <button
                  type="button"
                  className="pill stocks-star"
                  aria-pressed={inWatchlist}
                  aria-label={inWatchlist ? `${name} 관심 종목에서 빼기` : `${name} 관심 종목에 추가`}
                  title={inWatchlist ? '관심 종목에서 빼기' : '관심 종목에 추가'}
                  disabled={editor.saving}
                  onClick={() => void editor.commit(
                    inWatchlist ? editor.symbols.filter((s) => s !== symbol) : [...editor.symbols, symbol],
                  )}
                >
                  <span className="stocks-star-mark" aria-hidden="true">{inWatchlist ? '★' : '☆'}</span>관심종목
                </button>
              )}
              {/* Opens the price alert form of the right column (가설·알림) and moves there. */}
              <button
                type="button"
                className="pill stocks-head-alert"
                onClick={() => {
                  openAlertForm(true);
                  setAlertPending(true);
                }}
              >
                알림 추가
              </button>
            </>
          }
        />
      </Card>
      {/* The chart sits over the sub-tabs, so every sub-tab shows it. */}
      <Grid
        rows={[[{
          size: 'F',
          cards: {
            chart: (
              <Card
                aria-label="차트"
                className={[
                  'stocks-chart-card',
                  chartMore && 'is-more',
                  large && 'is-large',
                ].filter(Boolean).join(' ')}
              >
                <div className="stocks-chart-tools">
                  {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */}
                  <div className="stocks-segment" role="group" aria-label="기간">
                    {PERIOD_IDS.map((id) => (
                      <button key={id} type="button" aria-pressed={periodId === id} onClick={() => pickPeriod(id)}>
                        {PERIOD_LABEL[id]}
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
                        title={allowedIntervals.includes(item.id) ? undefined : `${PERIOD_LABEL[periodId]} 기간에는 쓸 수 없는 간격입니다`}
                        onClick={() => setChartInterval(item.id)}
                      >
                        {item.label}
                      </button>
                    ))}
                  </div>
                  {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a row of checkboxes */}
                  <div className="stocks-chart-toggles" role="group" aria-label="지표와 표시">
                    {TOGGLES.filter((item) => item.id !== 'trades' || fills.length > 0).map((item) => (
                      <label key={item.id} className={item.extra ? 'is-extra' : undefined}>
                        <input
                          type="checkbox"
                          className="stocks-chart-check"
                          checked={show[item.id]}
                          onChange={() => setShow((current) => ({ ...current, [item.id]: !current[item.id] }))}
                        />
                        {item.label}
                      </label>
                    ))}
                  </div>
                  {show.trades && fillBooks.size > 1 && (
                    // biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons
                    <div className="stocks-segment stocks-trade-books" role="group" aria-label="표시할 장부">
                      {(['A', 'B'] as const).map((book) => (
                        <button key={book} type="button" aria-pressed={books.has(book)} onClick={() => toggleBook(book)}>
                          <svg className={`stocks-trade-key is-buy is-book-${book.toLowerCase()}`} viewBox="0 0 16 16" aria-hidden="true">
                            <path d={TRADE_PATH.buy} />
                          </svg>
                          {BOOK_NAME[book]}
                        </button>
                      ))}
                    </div>
                  )}
                  <button type="button" className="pill pill-quiet stocks-chart-more" aria-expanded={chartMore}
                    onClick={() => setChartMore((open) => !open)}>
                    {chartMore ? '접기' : '더보기'}
                  </button>
                  <button type="button" className="pill pill-quiet stocks-chart-large" aria-pressed={large} onClick={() => setLarge((on) => !on)}>
                    {large ? '작게 보기' : '크게 보기'}
                  </button>
                </div>
                <div className="stocks-plot">
                  <div className="stocks-draw" role="toolbar" aria-label="그리기 (준비 중)" aria-orientation="vertical">
                    {DRAW_TOOLS.map((tool) => (
                      <button key={tool.id} type="button" className="stocks-draw-tool" aria-disabled="true" aria-label={tool.label} title={`${tool.label} · 준비 중`}>
                        <svg viewBox="0 0 16 16" aria-hidden="true"><path d={tool.path} /></svg>
                      </button>
                    ))}
                    <span className="stocks-draw-sep" aria-hidden="true" />
                    <button type="button" className="stocks-draw-tool" aria-disabled="true" aria-label="그린 것 지우기" title="그린 것 지우기 · 준비 중">
                      <svg viewBox="0 0 16 16" aria-hidden="true"><path d="M3 4.5h10M6.5 4.5V3h3v1.5M4.5 4.5l.7 9h5.6l.7-9" /></svg>
                    </button>
                  </div>
                  <div className="stocks-plot-main">
                    {chart.kind === 'loading' && <CardState kind="loading">차트를 불러오는 중입니다…</CardState>}
                    {chart.kind === 'failed' && <CardState kind="error">{chart.message}</CardState>}
                    {chart.kind === 'done' && chart.candles.length === 0 && <CardState kind="empty">표시할 시세가 없습니다.</CardState>}
                    {chart.kind === 'done' && chart.candles.length > 0 && (
                      <StockChart
                        key={symbol}
                        name={name}
                        candles={candles}
                        bars={bars}
                        interval={interval}
                        currency={currency}
                        range={isMinuteInterval(interval) || !show.range ? null : range}
                        show={show}
                        marks={marks}
                        fills={shownFills}
                        focus={focusDate}
                        reference={reference}
                        large={large}
                        filingsHref={stocksHash('stock', symbol, 'filings')}
                        onOpenFilings={openFilings}
                      />
                    )}
                    {daily !== null && <SignalChips daily={daily} currency={currency} />}
                  </div>
                </div>
              </Card>
            ),
          },
        }]]}
      />
      <div className="stocks-subtabs-row">
        <PageTabs
          name="stock-sub"
          label="종목 화면"
          className="stocks-subtabs"
          current={sub}
          tabs={SUB_TABS.map((item) => ({ ...item, hash: stocksHash('stock', symbol, item.id), note: notes[item.id] }))}
        />
      </div>
      <PageTabPanel name="stock-sub" current={sub}>
        <Grid
          rows={subRows({
            flow: <FlowCard state={flows} />,
            reports: <ReportsCard symbol={symbol} price={quote?.price ?? null} currency={currency} />,
            news: <NewsCard symbol={symbol} title="뉴스" />,
            disclosures: (
              <DisclosuresCard
                symbol={symbol}
                readHref={filingsHash(symbol)}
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
            summary: (
              <ValueSummaryCard valuation={valuation} fundamentals={fundamentals?.data ?? null} factors={grade?.factors ?? null}
                reportsHref={stocksHash('stock', symbol, 'filings')} />
            ),
            financials: <FinancialsCard state={valuation} />,
            digest: <FilingDigestCard symbol={symbol} tick={tick} />,
            insiders: <InsiderTradesCard key={symbol} symbol={symbol} tick={tick} />,
            // US symbols have 13F holders and options; domestic ones foreign ownership and the lending balance.
            institutions: market === 'US' ? <SymbolInstitutionsCard symbol={symbol} /> : null,
            options: market === 'US' ? <OptionsCard symbol={symbol} tick={tick} /> : null,
            foreign: market === 'KR' ? <ForeignOwnershipCard state={flows} /> : null,
            lending: market === 'KR' ? <LendingCard state={flows} /> : null,
            margin: market === 'KR' ? <MarginCard state={flows} /> : null,
            shortPosition: market === 'KR' ? <ShortPositionCard state={flows} /> : null,
            grade: <GradeCard symbol={symbol} state={gradeState} />,
            etf: hasEtfCard(etfPremium) ? <EtfPremiumCard state={etfPremium} /> : null,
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
          })[sub]}
        />
      </PageTabPanel>
      {editor.saving && <Toast>관심 종목을 서버에 저장하는 중입니다…</Toast>}
      <SaveMessage state={editor.state} />
    </Workspace>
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
