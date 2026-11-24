import { useEffect, useRef, useState } from 'react';
import { getStockFundamentals, getStockQuotes } from './api.ts';
import { caches } from '../lib/cache.ts';
import type {
  FundamentalField,
  StockCandle,
  StockCurrency,
  StockFundamentals,
  StockInterval,
  StockQuote,
} from './model.ts';
import { FUNDAMENTAL_STATS, type FundamentalCell, fundamentalCell, fundamentalsNote } from './fundamentals.ts';
import { loadStockCandles } from './stockCandles.ts';
import { atr, cloudPosition, fiftyTwoWeekRange, ichimoku, isMaAligned, lastValue } from './stockIndicators.ts';
import { expectedRange, RANGE_HORIZON } from './expectedRange.ts';
import { RANGE_TOOLTIP, RangeCard } from './RangeCard.tsx';
import {
  CHART_PERIODS,
  type ChartPeriod,
  type ChartPeriodId,
  currencyOf,
  formatPrice,
  formatRate,
  holdingRows,
  marketOf,
  portfolioTotals,
  toneOf,
} from './stocks.ts';
import { PageLayout } from '../layout/PageLayout.tsx';
import { addDays, addSessions, kstToday } from './marketSchedule.ts';
import { eventWarning, sourceNotes, stockEventTitle, stockScheduleEvents } from './stockEvents.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus, formatTime } from '../widgets/CacheStatus.tsx';
import { Card, CardState } from '../widgets/Card.tsx';
import { SaveMessage, Toast } from '../widgets/SaveStatus.tsx';
import { ArrowChange } from './ArrowChange.tsx';
import { ScheduleList } from './MarketSchedule.tsx';
import { GradeCard, GradeChip, useSymbolGrade } from './Grades.tsx';
import { MarketWeatherStrip } from './MarketWeather.tsx';
import { FlowCard } from './FlowCard.tsx';
import { NewsCard } from './NewsCard.tsx';
import { ReportsCard } from './ReportsCard.tsx';
import { SymbolRules } from './Rules.tsx';
import { type ChartShow, StockChart } from './StockChart.tsx';
import { useWatchlistEditor } from './useWatchlistEditor.ts';

const INTERVALS: readonly { id: StockInterval; label: string }[] = [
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

type FundamentalsState = { symbol: string; data: StockFundamentals | null; error: string | null };

type ChartState =
  | { kind: 'loading' }
  | { kind: 'done'; candles: StockCandle[] }
  | { kind: 'failed'; message: string };

function messageOf(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

/** Candles of one symbol and interval; null interval loads nothing. Refreshes on every tick. */
function useCandles(accountId: number, symbol: string | null, interval: StockInterval | null, tick: number | null): ChartState {
  const [state, setState] = useState<ChartState>({ kind: 'loading' });
  const loadedKey = useRef<string | null>(null);
  useEffect(() => {
    if (symbol === null || interval === null) return;
    void tick;
    let current = true;
    const key = `${accountId}|${symbol}|${interval}`;
    // A tick refresh keeps the drawn chart; only a new symbol or interval shows the loading text.
    if (loadedKey.current !== key) setState({ kind: 'loading' });
    loadedKey.current = key;
    loadStockCandles(accountId, symbol, interval).then(
      (candles) => { if (current) setState({ kind: 'done', candles }); },
      (err: unknown) => {
        if (current) setState({ kind: 'failed', message: messageOf(err, '차트를 가져오지 못했습니다.') });
      },
    );
    return () => { current = false; };
  }, [accountId, symbol, interval, tick]);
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

/** Stock tab: quote header, chart with signals, and the side cards, in the board-2 layout. */
export function StockDetail({ accountId, symbol }: { accountId: number; symbol: string | null }) {
  const quotes = useCached(caches.stocksQuotes);
  const cachedQuote = symbol === null ? undefined : quotes.data?.find((q) => q.symbol === symbol);
  const [ownQuote, setOwnQuote] = useState<{ symbol: string; quote: StockQuote | null; error: string | null } | null>(null);
  const [periodId, setPeriodId] = useState<ChartPeriodId>('3M');
  const [interval, setChartInterval] = useState<StockInterval>('day');
  const [show, setShow] = useState<ChartShow>({ ma: true, cloud: false, volume: true });
  const editor = useWatchlistEditor();
  const gradeState = useSymbolGrade(symbol);
  const grade = gradeState.kind === 'done' ? gradeState.grade ?? undefined : undefined;
  // Each market refresh rewrites the indices cache, so its fetch time doubles as the refresh tick
  // for the symbol-specific requests below (a holding outside the watchlist, and the chart).
  const tick = useCached(caches.stocksIndices).fetchedAt;
  const events = useCached(caches.stocksEvents).data;
  const portfolio = useCached(caches.stocksPortfolio).data;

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

  // Day candles always load: the 52-week range, the expected range and the signal chips use them.
  const day = useCandles(accountId, symbol, 'day', tick);
  const other = useCandles(accountId, symbol, interval === 'day' ? null : interval, tick);
  const fundamentals = useFundamentals(symbol, tick);

  if (symbol === null) {
    return (
      <Card>
        <CardState kind="empty">홈에서 종목을 누르거나 위 검색창에서 종목을 찾으면 시세와 차트가 여기에 보입니다.</CardState>
      </Card>
    );
  }

  const own = ownQuote?.symbol === symbol ? ownQuote : null;
  const quote = cachedQuote ?? own?.quote ?? null;
  const currency = quote?.currency ?? currencyOf(symbol);
  const chart = interval === 'day' ? day : other;
  const period = CHART_PERIODS.find((p) => p.id === periodId) ?? CHART_PERIODS[0];
  const bars = period?.bars[interval] ?? 0;
  const daily = day.kind === 'done' ? day.candles : null;
  const inWatchlist = editor.symbols.includes(symbol);
  const holding = portfolio === null ? undefined : holdingRows(portfolio).find((r) => r.symbol === symbol && r.quantity > 0);
  // Earnings in the range window: from the symbol's schedule, which exists only for tracked symbols;
  // a symbol without any earnings date there is unknown rather than quiet.
  const market = marketOf(symbol);
  const lastDate = daily?.[daily.length - 1]?.date ?? null;
  const windowEnd = lastDate === null ? null : addSessions(lastDate, RANGE_HORIZON, market);
  const earningsDates = (holding !== undefined || inWatchlist ? events?.events ?? [] : [])
    .filter((e) => e.symbol === symbol && e.kind === 'earnings')
    .sort((a, b) => a.date.localeCompare(b.date));
  const nextEarnings = earningsDates.find((e) => lastDate !== null && windowEnd !== null && e.date > lastDate && e.date <= windowEnd) ?? null;
  const range = daily === null ? null : expectedRange(daily, market, earningsDates.length === 0 ? null : nextEarnings !== null);
  const yearRange = daily === null ? null : fiftyTwoWeekRange(daily);
  const name = quote?.name ?? symbol;
  const price = (value: number) => formatPrice(value, currency);
  const statsLatest = fundamentals?.data?.latest ?? null;
  const cell = (field: FundamentalField): FundamentalCell =>
    fundamentals?.error ? { text: 'N/A', reason: '불러오기 실패' } : fundamentalCell(fundamentals?.data ?? null, field);

  function pickPeriod(next: ChartPeriod) {
    setPeriodId(next.id);
    if (next.bars[interval] === undefined) {
      setChartInterval(INTERVALS.find((item) => next.bars[item.id] !== undefined)?.id ?? 'day');
    }
  }

  return (
    <>
      <PageLayout
        page="stocksDetail"
        cards={{
          weather: <MarketWeatherStrip />,
          quote: (
            <Card className="stocks-quote" aria-labelledby="stocks-quote-h">
              <div className="stocks-quote-head">
                <div className="stocks-quote-title">
                  <h2 id="stocks-quote-h">{name}</h2>
                  <span className="stocks-sub">{symbol} · {quote?.market ?? marketOf(symbol)}</span>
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
                <div className="stocks-badges">
                  {grade === undefined
                    ? <span className="stocks-badge is-quiet">등급 없음</span>
                    : <GradeChip grade={grade.grade} named />}
                  <EventWarning symbol={symbol} />
                </div>
              </div>
              {quote !== null ? (
                <p className="stocks-quote-line">
                  <strong className="stocks-quote-price">{price(quote.price)}</strong>
                  <ArrowChange change={quote.change} rate={quote.changeRate} format={price} />
                  {quote.at !== null && <span className="stocks-sub">{formatTime(Date.parse(quote.at))} 기준</span>}
                </p>
              ) : own?.error ? (
                <CardState kind="error">{own.error}</CardState>
              ) : own !== null ? (
                <CardState kind="empty">시세 없음</CardState>
              ) : (
                <CardState kind="loading">시세를 불러오는 중입니다…</CardState>
              )}
              <dl className="stocks-stats">
                {FUNDAMENTAL_STATS.map(({ field, label }) => (
                  <div key={field}><dt>{label}</dt><StatValue cell={cell(field)} /></div>
                ))}
                <div>
                  <dt>52주 범위</dt>
                  <dd>
                    {yearRange !== null
                      ? `${price(yearRange.low)} – ${price(yearRange.high)}`
                      : day.kind === 'loading' ? '…' : '—'}
                  </dd>
                </div>
                <div><dt>외국인 지분율</dt><StatValue cell={cell('foreignRate')} /></div>
              </dl>
              {statsLatest !== null && <p className="stocks-sub stocks-stats-note">{fundamentalsNote(statsLatest)}</p>}
            </Card>
          ),
          chart: (
            <Card
              title="차트"
              meta={
                <>
                  {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */}
                  <div className="stocks-segment" role="group" aria-label="기간">
                    {CHART_PERIODS.map((item) => (
                      <button key={item.id} type="button" aria-pressed={periodId === item.id} onClick={() => pickPeriod(item)}>
                        {item.id}
                      </button>
                    ))}
                  </div>
                  {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */}
                  <div className="stocks-segment" role="group" aria-label="봉 간격">
                    {INTERVALS.map((item) => (
                      <button
                        key={item.id}
                        type="button"
                        aria-pressed={interval === item.id}
                        disabled={period?.bars[item.id] === undefined}
                        title={period?.bars[item.id] === undefined ? `${period?.id} 기간에는 쓸 수 없는 간격입니다` : undefined}
                        onClick={() => setChartInterval(item.id)}
                      >
                        {item.label}
                      </button>
                    ))}
                  </div>
                </>
              }
              actions={
                /* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */
                <div className="stocks-chart-toggles" role="group" aria-label="보조 지표">
                  {TOGGLES.map((item) => (
                    <button
                      key={item.id}
                      type="button"
                      className={`stocks-toggle-chip is-${item.id}`}
                      aria-pressed={show[item.id]}
                      onClick={() => setShow((current) => ({ ...current, [item.id]: !current[item.id] }))}
                    >
                      {item.label}
                    </button>
                  ))}
                </div>
              }
            >
              {chart.kind === 'loading' && <CardState kind="loading">차트를 불러오는 중입니다…</CardState>}
              {chart.kind === 'failed' && <CardState kind="error">{chart.message}</CardState>}
              {chart.kind === 'done' && chart.candles.length === 0 && <CardState kind="empty">표시할 시세가 없습니다.</CardState>}
              {chart.kind === 'done' && chart.candles.length > 0 && (
                <StockChart candles={chart.candles} bars={bars} interval={interval} currency={currency} range={range} show={show} />
              )}
              {daily !== null && <SignalChips daily={daily} currency={currency} />}
            </Card>
          ),
          flow: <FlowCard symbol={symbol} />,
          reports: <ReportsCard symbol={symbol} price={quote?.price ?? null} currency={currency} />,
          news: <NewsCard symbol={symbol} title="뉴스" />,
          grade: <GradeCard symbol={symbol} state={gradeState} />,
          range: (
            <Card
              title="1개월 예상 범위"
              actions={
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
                  average={holding === undefined ? null : holding.cost / holding.quantity}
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
            <Card title="이 종목 일정">
              <SymbolEvents symbol={symbol} />
            </Card>
          ),
          mine: (
            <Card title="내 보유 · 규칙">
              <MyHolding symbol={symbol} />
              <SymbolRules symbol={symbol} />
            </Card>
          ),
        }}
      />
      {editor.saving && <Toast>관심 종목을 서버에 저장하는 중입니다…</Toast>}
      <SaveMessage state={editor.state} />
    </>
  );
}

/** Badge for the symbol's nearest earnings, dividend or lock-up date within two weeks. */
function EventWarning({ symbol }: { symbol: string }) {
  const events = useCached(caches.stocksEvents).data?.events ?? [];
  const warning = eventWarning(events, symbol, kstToday(new Date()));
  if (warning === null) return <span className="stocks-badge is-quiet">2주 안 일정 없음</span>;
  return (
    <span className="stocks-badge is-warning" title={stockEventTitle(warning.event)}>
      {warning.label}{warning.event.estimated && ' (예상)'}
    </span>
  );
}

/** This symbol's upcoming earnings, dividend and lock-up dates. */
function SymbolEvents({ symbol }: { symbol: string }) {
  const cached = useCached(caches.stocksEvents);
  const watchlist = useCached(caches.stocksWatchlist).data ?? [];
  const held = useCached(caches.stocksPortfolio).data?.accounts.some((a) => a.holdings.some((h) => h.symbol === symbol)) ?? false;
  const today = kstToday(new Date());
  const rows = stockScheduleEvents((cached.data?.events ?? []).filter((e) => e.symbol === symbol), today, addDays(today, 400));
  const notes = sourceNotes((cached.data?.sources ?? []).filter((s) =>
    marketOf(symbol) === 'KR' ? s.id === 'dart' || s.id === 'datagokr' : s.id !== 'dart' && s.id !== 'datagokr'));
  if (!held && !watchlist.includes(symbol)) {
    return <p className="card-note">관심 종목이나 보유 종목의 일정만 모읍니다. ☆로 관심 종목에 넣으면 다음 갱신 때 보입니다.</p>;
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

/** Average price, return and weight of a held symbol, across every account. */
function MyHolding({ symbol }: { symbol: string }) {
  const portfolio = useCached(caches.stocksPortfolio);
  const p = portfolio.data;
  if (p === null) return <CardState kind="empty">보유 자료를 아직 가져오지 않았습니다.</CardState>;
  const row = holdingRows(p).find((r) => r.symbol === symbol);
  if (row === undefined || row.quantity === 0) return <CardState kind="empty">보유하지 않은 종목</CardState>;
  const total = portfolioTotals(p).value;
  const rate = row.profitLoss === null || row.cost === 0 ? null : row.profitLoss / row.cost * 100;
  const weight = row.valueKrw === null || total <= 0 ? null : row.valueKrw / total * 100;
  return (
    <dl className="stocks-stats is-three">
      <div><dt>평균 단가</dt><dd>{formatPrice(row.cost / row.quantity, row.currency)}</dd></div>
      <div><dt>수익률</dt><dd className={`stock-${toneOf(rate)}`}>{formatRate(rate)}</dd></div>
      <div><dt>비중</dt><dd>{weight === null ? '—' : `${weight.toFixed(1)}%`}</dd></div>
    </dl>
  );
}
