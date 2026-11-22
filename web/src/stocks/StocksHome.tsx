import { useEffect, useState } from 'react';
import { getStockQuotes } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import type { EconomyIndicator, IndexClose, MarketIndexCode, StockQuote } from '../lib/model.ts';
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
  sparklinePoints,
  toneOf,
} from '../lib/stocks.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus, formatTime } from '../widgets/CacheStatus.tsx';
import { ArrowChange } from './ArrowChange.tsx';
import { MarketSchedule } from './MarketSchedule.tsx';
import { PlannedNote } from './PlannedNote.tsx';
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

const WEATHER_SIGNALS = ['장단기 금리차 (10년−2년)', '하이일드 스프레드', 'VIX'] as const;
const RATE_KRW = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 2, maximumFractionDigits: 2 });
const formatKrw = (value: number) => formatPrice(value, 'KRW');

/** Home tab (board 1): market weather, indices, holdings, watchlist ranking and the side cards. */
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
    <div className="stocks-home">
      <section className="stocks-panel stocks-weather" aria-labelledby="stocks-weather-h">
        <div className="stocks-weather-title">
          <h2 id="stocks-weather-h">시장 날씨</h2>
          <PlannedNote />
        </div>
        <ul className="stocks-weather-cards">
          {WEATHER_SIGNALS.map((name) => (
            <li key={name}>
              <span>{name}</span>
              <PlannedNote compact />
            </li>
          ))}
        </ul>
      </section>
      <IndexCards closingRate={closingRate} />
      <div className="stocks-home-cols">
        <div className="stocks-home-main">
          <HoldingsSummary selected={selected} onOpen={onOpen} />
          <section className="stocks-panel stocks-card" aria-labelledby="stocks-rank-h">
            <div className="stocks-card-head">
              <h2 id="stocks-rank-h">관심 종목 순위</h2>
              <span className="stocks-sub">관심 종목 안에서 상대 순위 · 매일 장 마감 후 갱신</span>
            </div>
            <div className="stocks-grade-scale is-wide" aria-hidden="true">
              {(['m3', 'm2', 'm1', '0', 'p1', 'p2', 'p3'] as const).map((grade) => (
                <span key={grade} className={`stocks-grade is-${grade}`} />
              ))}
            </div>
            <PlannedNote what="등급 분포와 등급 순위" />
            <WatchlistPanel selected={selected} onSelect={onOpen} />
          </section>
        </div>
        <aside className="stocks-home-side" aria-label="경제 지표·일정·규칙·뉴스">
          <section className="stocks-panel stocks-card" aria-labelledby="stocks-economy-h">
            <div className="stocks-card-head"><h2 id="stocks-economy-h">경제 지표 · 한국은행 ECOS</h2></div>
            <CacheStatus cached={economy} label="ECOS 경제 지표" />
            {economy.data === null && economy.error === null && <p className="stocks-note">아직 자료를 가져오지 않았습니다.</p>}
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
          </section>
          <section className="stocks-panel stocks-card" aria-labelledby="stocks-upcoming-h">
            <div className="stocks-card-head"><h2 id="stocks-upcoming-h">다가오는 일정</h2></div>
            <MarketSchedule days={30} limit={6} label="다가오는 일정" />
          </section>
          <section className="stocks-panel stocks-card" aria-labelledby="stocks-rules-h">
            <div className="stocks-card-head"><h2 id="stocks-rules-h">내 규칙 감시</h2></div>
            <PlannedNote what="손절선·비중 한도·매수 금지 규칙" />
          </section>
          <section className="stocks-panel stocks-card" aria-labelledby="stocks-home-news-h">
            <div className="stocks-card-head"><h2 id="stocks-home-news-h">내 종목 뉴스</h2></div>
            <PlannedNote />
          </section>
        </aside>
      </div>
    </div>
  );
}

/** Index cards with three-month sparklines (domestic only: Toss has no US index candles), the won-dollar rate and the US 10-year yield slot. */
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
            <li key={code} className="stocks-panel stocks-index-card">
              <span className="stocks-index-name">{label}</span>
              {index === undefined ? (
                <span className="stocks-note">{indices.data === null ? '아직 자료를 가져오지 않았습니다.' : '자료 없음'}</span>
              ) : index.error !== null ? (
                <span className="stocks-note">{INDEX_ERROR[index.error]}</span>
              ) : (
                <>
                  <strong className="stocks-index-value">{index.value === null ? '—' : formatIndex(index.value)}</strong>
                  <ArrowChange change={index.change} rate={index.changeRate} format={formatIndex} />
                  {index.history.length >= 2 && <IndexSparkline history={index.history} />}
                  {index.at !== null && <span className="stocks-sub">{formatTime(Date.parse(index.at))}</span>}
                </>
              )}
            </li>
          );
        })}
        <li className="stocks-panel stocks-index-card">
          <span className="stocks-index-name">원/달러</span>
          {usdKrw === null ? (
            closingRate?.value != null ? (
              <>
                <strong className="stocks-index-value">{RATE_KRW.format(closingRate.value)}</strong>
                <span className="stocks-sub">ECOS 종가 · {formatEconomyPeriod(closingRate.period)}</span>
              </>
            ) : <span className="stocks-note">환율 없음</span>
          ) : (
            <strong className="stocks-index-value">{RATE_KRW.format(usdKrw)}</strong>
          )}
        </li>
        <li className="stocks-panel stocks-index-card">
          <span className="stocks-index-name">미국 10년물</span>
          <PlannedNote />
        </li>
      </ul>
      <CacheStatus cached={indices} label="지수" />
    </section>
  );
}

/** Daily closes as a line coloured by the change over the span. */
function IndexSparkline({ history }: { history: readonly IndexClose[] }) {
  const first = history[0];
  const last = history[history.length - 1];
  if (first === undefined || last === undefined) return null;
  const tone = toneOf(last.close - first.close);
  return (
    <svg className={`stocks-index-spark stock-${tone}`} viewBox="0 0 100 32" preserveAspectRatio="none" role="img"
      aria-label={`${first.date}부터 ${last.date}까지 종가 추이`}>
      <polyline points={sparklinePoints(history.map((p) => p.close), 100, 32)} vectorEffect="non-scaling-stroke" />
    </svg>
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
  const totals = p === null ? null : portfolioTotals(p);
  const complete = totals !== null && totals.unpriced === 0 && !totals.excludedUsd;
  const today = p === null || !complete ? null : todayChange(rows, p.usdKrw, quoteOf);
  const base = totals === null || today === null ? 0 : totals.value - today;

  return (
    <section className="stocks-panel stocks-card" aria-labelledby="stocks-holdings-h">
      <div className="stocks-card-head">
        <h2 id="stocks-holdings-h">보유 종목</h2>
        {totals !== null && (
          <span className="stocks-sub">총평가 <strong className="stocks-total">{formatKrw(totals.value)}</strong></span>
        )}
        {today !== null && (
          <span className="stocks-today">
            오늘 <ArrowChange change={today} rate={base > 0 ? today / base * 100 : null} format={formatKrw} />
          </span>
        )}
        {rows.length > 0 && <span className="stocks-sub stocks-card-hint">종목 이름을 누르면 상세로 이동</span>}
      </div>
      <CacheStatus cached={portfolio} label="보유 자료" />
      {quoteError !== null && <p className="cache-error" role="status">관심 종목 밖 보유 종목의 시세를 가져오지 못했습니다: {quoteError}</p>}
      {p === null ? (
        <p className="stocks-note">아직 자료를 가져오지 않았습니다.</p>
      ) : rows.length === 0 ? (
        <p className="stocks-note">보유 종목이 없습니다.</p>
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
                    <td className="is-left"><PlannedNote compact /></td>
                    <td className="is-left"><PlannedNote compact /></td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
