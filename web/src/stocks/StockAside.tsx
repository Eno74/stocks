// The stock tab's right column: 오늘 시세 (today's and the year's range), 체결 (live trades), 가설·알림
// (the symbol's theses and price alerts) and 보유 주체 (who holds and who trades it).
import { formatKrw, formatLargeAmount, formatPointChange, formatUsd } from '../lib/format.ts';
import { pushHash, stocksHash } from '../lib/route.ts';
import { Card, CardState } from '../ui/Card.tsx';
import { SymbolAlerts, useAlerts } from './Alerts.tsx';
import { flowsNote, type FlowsState, shortDate as flowDate } from './FlowCard.tsx';
import { foreignChange, formatShares } from './flows.ts';
import { type InsidersState, useInsiders } from './InsiderTradesCard.tsx';
import { type InstitutionsState, useInstitutions } from './InstitutionsCard.tsx';
import {
  formatPoints, formatWeight, latestPeriod, quarterName, type WatchlistPosition, watchlistPositions, weightChange,
} from './institutions.ts';
import { liveLabelOf, TRADE_ROWS, tradingDateOf, useLive } from './live.ts';
import type { LiveTick, StockCandle, StockCurrency, StockInsiderTrade, StockQuote } from './model.ts';
import { fiftyTwoWeekRange, volumeRatio } from './stockIndicators.ts';
import { formatPrice, marketOf, toneOf } from './stocks.ts';
import { SymbolTheses, useTheses } from './Theses.tsx';

/** Trades shown; the rest of the kept list waits for the next ones. */
const TRADES_SHOWN = 8;
/** The insiders' trades of this many days. */
const INSIDER_DAYS = 90;
const INSIDER_ROWS = 4;
const HOLDER_ROWS = 3;

const WHOLE = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 0 });

function clockOf(at: string): string {
  return new Date(at).toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
}

/** Tick rule: each trade's direction against the one before it, an unchanged price keeping the last direction. */
function tickTones(trades: readonly LiveTick[]): ('up' | 'down' | 'flat')[] {
  const tones: ('up' | 'down' | 'flat')[] = new Array(trades.length).fill('flat');
  let last: 'up' | 'down' | 'flat' = 'flat';
  for (let i = trades.length - 2; i >= 0; i--) {
    const move = toneOf((trades[i]?.price ?? 0) - (trades[i + 1]?.price ?? 0));
    if (move !== 'flat') last = move;
    tones[i] = last;
  }
  return tones;
}

/** 체결: the symbol's trades since the page opened it, newest first, from the Toss trade stream. */
export function TradesCard({ symbol, currency }: { symbol: string; currency: StockCurrency }) {
  const live = useLive();
  const trades = live.trades.get(symbol) ?? [];
  const mode = live.status?.symbols[symbol];
  const label = liveLabelOf(live, symbol, Date.now());
  const newest = trades[0];
  const tones = tickTones(trades.slice(0, TRADES_SHOWN + 1));
  const shown = Math.min(trades.length, TRADES_SHOWN);
  return (
    <Card
      title="체결"
      className="stocks-trades"
      meta={<span className="stocks-sub">{[shown === 0 ? null : `마지막 ${shown}건`, label].filter(Boolean).join(' · ') || '토스'}</span>}
      summary={newest === undefined ? undefined : formatPrice(newest.price, currency)}
    >
      {trades.length === 0 ? (
        <CardState kind="empty">
          {live.status === null
            ? '실시간 시세에 연결되어 있지 않습니다.'
            : '이 화면을 연 뒤 들어온 체결이 아직 없습니다. 장이 열리면 여기에 쌓입니다.'}
        </CardState>
      ) : (
        <table className="stocks-table stocks-trades-table" aria-label="최근 체결">
          <thead>
            <tr>
              <th scope="col">시각</th>
              <th scope="col">가격</th>
              <th scope="col">수량</th>
            </tr>
          </thead>
          <tbody>
            {trades.slice(0, TRADES_SHOWN).map((t, i) => (
              <tr key={t.seq} className={`stock-${tones[i]}`}>
                <td>{clockOf(t.at)}</td>
                <td>{formatPrice(t.price, currency)}</td>
                <td>{t.volume === undefined ? '—' : WHOLE.format(t.volume)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <p className="stocks-source-note">
        {mode === 'poll'
          ? '이 종목은 10초마다 현재가를 받습니다(체결 수량 없음)'
          : `토스 실시간 체결 · 0.5초마다 마지막 체결 하나 · 최근 ${TRADE_ROWS}건까지`}
      </p>
    </Card>
  );
}

/** Where value sits between low and high, 0 to 1. */
function positionIn(value: number, low: number, high: number): number {
  return high > low ? Math.min(1, Math.max(0, (value - low) / (high - low))) : 0.5;
}

function RangeBar({ label, value, low, high, lowNote, highNote, currency }: {
  label: string;
  value: number;
  low: number;
  high: number;
  lowNote?: string;
  highNote?: string;
  currency: StockCurrency;
}) {
  const at = positionIn(value, low, high);
  return (
    <div className="stocks-range-bar">
      <div className="stocks-range-bar-head">
        <span>{label}</span>
        <span className="stocks-sub stocks-range-bar-at">{Math.round(at * 100)}% 지점</span>
      </div>
      <div className="stocks-range-bar-track" role="img" aria-label={`${label}: ${formatPrice(low, currency)}에서 ${formatPrice(high, currency)} 사이 ${Math.round(at * 100)}% 지점`}>
        <span className="stocks-range-bar-fill" style={{ width: `${at * 100}%` }} />
        <span className="stocks-range-bar-mark" style={{ left: `${at * 100}%` }} />
      </div>
      <div className="stocks-range-bar-ends">
        <span className="stock-down">{formatPrice(low, currency)}{lowNote === undefined ? '' : ` · ${lowNote}`}</span>
        <span className="stock-up">{formatPrice(high, currency)}{highNote === undefined ? '' : ` · ${highNote}`}</span>
      </div>
    </div>
  );
}

function shortDate(date: string): string {
  return `${date.slice(5, 7)}/${date.slice(8, 10)}`;
}

/**
 * The quote's trading day: its daily candle (null until that day has one) with the live price folded into
 * the high and low, the 52-week range of the daily candles, and a price's colour against the previous close.
 */
function dayQuoteOf(symbol: string, quote: StockQuote | null, daily: readonly StockCandle[] | null) {
  const last = daily?.[daily.length - 1];
  const quoteDay = quote?.at == null ? null : tradingDateOf(symbol, Date.parse(quote.at));
  const today = last !== undefined && quote !== null && last.date === quoteDay ? last : null;
  const prev = quote?.previousClose ?? null;
  return {
    quoteDay,
    today,
    prev,
    high: today === null || quote === null ? null : Math.max(today.high, quote.price),
    low: today === null || quote === null ? null : Math.min(today.low, quote.price),
    year: daily === null ? null : fiftyTwoWeekRange(daily),
    tone: (value: number | null) => (value === null || prev === null ? undefined : `stock-${toneOf(value - prev)}`),
  };
}

/**
 * 오늘 시세: the open, high, low and volume of the quote's trading day (its daily candle with the live price
 * folded in), the previous close, and where the price sits in today's and the 52-week range.
 */
export function DayQuoteCard({ symbol, quote, daily, currency, loading }: {
  symbol: string;
  quote: StockQuote | null;
  daily: readonly StockCandle[] | null;
  currency: StockCurrency;
  loading: boolean;
}) {
  const { quoteDay, today, prev, high, low, year, tone } = dayQuoteOf(symbol, quote, daily);
  const ratio = daily === null || today === null ? null : volumeRatio(daily);
  const price = (value: number | null | undefined) => (value == null ? '—' : formatPrice(value, currency));
  return (
    <Card
      title="오늘 시세"
      className="stocks-day"
      meta={<span className="stocks-sub">{quote?.market ?? marketOf(symbol)}{quoteDay === null ? '' : ` · ${shortDate(quoteDay)}`}</span>}
      summary={low === null || high === null ? undefined : `${price(low)} – ${price(high)}`}
    >
      {quote === null ? (
        <CardState kind={loading ? 'loading' : 'empty'}>{loading ? '시세를 불러오는 중입니다…' : '시세 없음'}</CardState>
      ) : (
        <>
          {/* Two columns read across: the day's prices on the left, the previous close and volume on the right. */}
          <dl className="stocks-day-stats">
            <div><dt>시가</dt><dd className={tone(today?.open ?? null)}>{price(today?.open)}</dd></div>
            <div><dt>전일</dt><dd>{price(prev)}</dd></div>
            <div><dt>고가</dt><dd className={tone(high)}>{price(high)}</dd></div>
            <div><dt>거래량</dt><dd>{today === null ? '—' : formatShares(today.volume)}</dd></div>
            <div><dt>저가</dt><dd className={tone(low)}>{price(low)}</dd></div>
            <div><dt>20일 평균 대비</dt><dd>{ratio === null ? '—' : `${WHOLE.format(ratio)}%`}</dd></div>
          </dl>
          {low !== null && high !== null && <RangeBar label="오늘 범위" value={quote.price} low={low} high={high} currency={currency} />}
          {year !== null && (
            <RangeBar label="52주 범위" value={quote.price} low={Math.min(year.low, quote.price)} high={Math.max(year.high, quote.price)}
              lowNote={shortDate(year.lowDate)} highNote={shortDate(year.highDate)} currency={currency} />
          )}
          {today === null && <p className="stocks-source-note">이 거래일의 일봉이 아직 없어 시가·고가·저가를 비워 둡니다</p>}
        </>
      )}
    </Card>
  );
}

/**
 * 오늘 시세 in one line for the stock header on phones, where that card starts hidden: the day's high and
 * low, its volume and the 52-week range in short amounts.
 */
export function DayQuoteStrip({ symbol, quote, daily, currency }: {
  symbol: string;
  quote: StockQuote;
  daily: readonly StockCandle[] | null;
  currency: StockCurrency;
}) {
  const { today, high, low, year, tone } = dayQuoteOf(symbol, quote, daily);
  // Without 원, as in the rail, so four figures fit a phone's line.
  const plain = (value: number | null) => (value === null ? '—' : currency === 'KRW' ? formatKrw(value, false) : formatUsd(value));
  const short = (value: number) => formatLargeAmount(value, currency);
  return (
    <dl className="stocks-head-day">
      <div><dt>고가</dt><dd className={tone(high)}>{plain(high)}</dd></div>
      <div><dt>저가</dt><dd className={tone(low)}>{plain(low)}</dd></div>
      <div><dt>거래량</dt><dd>{today === null ? '—' : formatShares(today.volume)}</dd></div>
      <div>
        <dt>52주</dt>
        <dd>{year === null ? '—' : `${short(Math.min(year.low, quote.price))}–${short(Math.max(year.high, quote.price))}`}</dd>
      </div>
    </dl>
  );
}

/**
 * 가설·알림: the symbol's theses and its Discord price alerts in one card. The alert form's open state is
 * the page's, so the header's 알림 추가 opens it too.
 */
export function PlansCard({ symbol, price, currency, addingAlert, onAddingAlert }: {
  symbol: string;
  price: number | null;
  currency: StockCurrency;
  addingAlert: boolean;
  onAddingAlert(open: boolean): void;
}) {
  const theses = useTheses(symbol);
  const alerts = useAlerts(symbol);
  const open = theses.state !== null && 'list' in theses.state ? theses.state.list.filter((t) => t.status === 'open').length : null;
  const count = alerts.state !== null && 'data' in alerts.state ? alerts.state.data.alerts.length : null;
  return (
    <Card
      title="가설·알림"
      className="stocks-plans"
      meta={<span className="stocks-sub">이 종목 · 종가 판정</span>}
      summary={[open === null ? null : `가설 ${open}건`, count === null ? null : `알림 ${count}개`].filter(Boolean).join(' · ') || undefined}
    >
      <SymbolTheses symbol={symbol} price={price} currency={currency} theses={theses} />
      <SymbolAlerts symbol={symbol} price={price} currency={currency} alerts={alerts} adding={addingAlert} onAdding={onAddingAlert} />
    </Card>
  );
}

function InsiderRows({ trades, currency }: { trades: readonly StockInsiderTrade[]; currency: StockCurrency }) {
  return (
    <ul className="stocks-holders-list">
      {trades.map((t) => {
        const signed = t.side === 'buy' ? t.shares : -t.shares;
        return (
          <li key={`${t.filingId}|${t.date}|${t.code}|${t.shares}|${t.name}`} className="stocks-holders-row">
            <span className="stocks-holders-who">
              <span className="stocks-name">{t.name}</span>
              <span className="stocks-sub stocks-holders-role">{t.role}</span>
            </span>
            <span className={`stock-${toneOf(signed)}`} title={t.price === null ? undefined : `단가 ${formatPrice(t.price, currency)}`}>
              {t.side === 'buy' ? '매수' : '매도'} {formatShares(signed, true)}
            </span>
            <span className="stocks-sub">{shortDate(t.date)}</span>
          </li>
        );
      })}
    </ul>
  );
}

/** Who holds and trades one symbol, read once for the right column and the flows tab's key figure. */
export interface Holders {
  insiders: InsidersState | null;
  institutions: InstitutionsState | null;
  /** The insiders' trades of the last 90 days; null until they load. */
  recent: StockInsiderTrade[] | null;
  /** The followed 13F managers that reported the symbol. */
  holderRows: WatchlistPosition[];
  /** The newest 13F quarter reported. */
  period: string | null;
}

export function useHolders(symbol: string | null, tick: number | null): Holders {
  const insiders = useInsiders(symbol, tick);
  const institutions = useInstitutions();
  const data = insiders?.kind === 'done' ? insiders.data : null;
  const since = new Date(Date.now() - INSIDER_DAYS * 86_400_000).toISOString().slice(0, 10);
  const recent = data === null ? null : data.trades.filter((t) => t.date >= since);
  const managers = institutions !== null && 'data' in institutions ? institutions.data.managers : null;
  const holderRows = managers === null ? [] : watchlistPositions(managers).filter((p) => p.symbol === symbol);
  return { insiders, institutions, recent, holderRows, period: managers === null ? null : latestPeriod(managers) };
}

/**
 * 외국인 보유율 in the right column (domestic symbols): the share foreigners hold as a bar of all listed
 * shares, with its one-month change.
 */
function ForeignShare({ flows }: { flows: FlowsState | null }) {
  const rates = flows?.kind === 'done' ? flows.data.foreignRates : [];
  const last = rates.at(-1);
  const change = foreignChange(rates, 30);
  const note = flows?.kind === 'done' ? flowsNote(flows.data) : null;
  return (
    <section className="stocks-holders-part" aria-label="외국인 보유율">
      <div className="stocks-holders-head">
        <span>외국인 보유율</span>
        {last !== undefined && <span>{flowDate(last.date)} 기준</span>}
      </div>
      {flows === null ? (
        <CardState kind="loading">불러오는 중입니다…</CardState>
      ) : flows.kind === 'failed' ? (
        <CardState kind="error">{flows.message}</CardState>
      ) : note !== null ? (
        <p className="card-note">{note}</p>
      ) : last === undefined ? (
        <p className="card-note">아직 모은 자료가 없습니다.</p>
      ) : (
        <>
          <div className="stocks-holders-share" role="img" aria-label={`상장 주식 중 외국인 ${last.rate.toFixed(2)}%`}>
            <i style={{ width: `${Math.min(100, Math.max(0, last.rate))}%` }} />
          </div>
          <div className="stocks-holders-row">
            <span className="stocks-holders-who stocks-sub">상장 주식 중</span>
            <span>{last.rate.toFixed(2)}%</span>
            <span className={`stock-${toneOf(change)}`}>{change === null ? '—' : `1개월 ${formatPointChange(change)}`}</span>
          </div>
        </>
      )}
    </section>
  );
}

/**
 * 보유 주체: for a US symbol the followed 13F managers that reported it and the Form 4 trades, for a
 * Korean one the foreign ownership and the DART insider and large-holder trades; the last 90 days of
 * open-market trades first.
 */
export function HoldersCard({ symbol, holders, flows }: { symbol: string; holders: Holders; flows: FlowsState | null }) {
  const us = marketOf(symbol) === 'US';
  const { insiders, institutions, recent, holderRows, period } = holders;
  const open = (recent ?? []).filter((t) => t.openMarket);
  const shown = (open.length > 0 ? open : recent ?? []).slice(0, INSIDER_ROWS);

  return (
    <Card
      title="보유 주체"
      className="stocks-holders"
      meta={<span className="stocks-sub">{us ? `13F${period === null ? '' : ` ${quarterName(period)}`} · Form 4 ${INSIDER_DAYS}일` : `DART · 최근 ${INSIDER_DAYS}일`}</span>}
      summary={recent === null ? undefined : `내부자 ${recent.length}건${us ? ` · 기관 ${holderRows.length}곳` : ''}`}
    >
      {!us && <ForeignShare flows={flows} />}
      {us && (
        <section className="stocks-holders-part" aria-label="13F 팔로우 기관">
          <div className="stocks-holders-head"><span>13F 팔로우 기관</span><span>비중 · 변화</span></div>
          {institutions === null ? (
            <CardState kind="loading">13F 보유를 불러오는 중입니다…</CardState>
          ) : 'error' in institutions ? (
            <CardState kind="error">{institutions.error}</CardState>
          ) : !institutions.data.configured ? (
            <CardState kind="empty">따르는 기관이 없습니다.</CardState>
          ) : holderRows.length === 0 ? (
            <CardState kind="empty">{institutions.data.matched ? '최근 두 분기 보고에 이 종목이 없습니다.' : '관심 종목과 아직 대조하지 못했습니다.'}</CardState>
          ) : (
            <ul className="stocks-holders-list">
              {holderRows.slice(0, HOLDER_ROWS).map(({ cik, manager, holding }) => {
                const change = weightChange(holding);
                return (
                  <li key={`${cik}|${holding.cusip}|${holding.putCall}`} className="stocks-holders-row">
                    <span className="stocks-holders-who"><span className="stocks-name">{manager}</span></span>
                    <span>{holding.change === 'exited' ? '—' : formatWeight(holding.weights[0] ?? null)}</span>
                    <span className={holding.change === 'new' ? 'stock-up' : `stock-${toneOf(change)}`}>
                      {holding.change === 'new' ? '신규' : holding.change === 'exited' ? '전량 매도' : change === null ? '—' : formatPoints(change)}
                    </span>
                  </li>
                );
              })}
            </ul>
          )}
        </section>
      )}
      <section className="stocks-holders-part" aria-label="내부자">
        <div className="stocks-holders-head"><span>{us ? '내부자 (Form 4)' : '임원·주요 주주 (DART)'}</span></div>
        {insiders === null ? (
          <CardState kind="loading">내부자 거래를 불러오는 중입니다…</CardState>
        ) : insiders.kind === 'failed' ? (
          <CardState kind="error">내부자 거래를 가져오지 못했습니다.</CardState>
        ) : !insiders.data.tracked ? (
          <p className="card-note">관심 종목의 거래만 모읍니다.</p>
        ) : insiders.data.status === 'unconfigured' ? (
          <CardState kind="error">지분 공시 출처가 설정되지 않았습니다.</CardState>
        ) : insiders.data.status === 'pending' ? (
          <CardState kind="loading">지난 1년 지분 공시를 읽는 중입니다…</CardState>
        ) : shown.length === 0 ? (
          <CardState kind="empty">최근 {INSIDER_DAYS}일 보고된 거래가 없습니다.</CardState>
        ) : (
          <InsiderRows trades={shown} currency={insiders.data.currency} />
        )}
      </section>
      <button type="button" className="stocks-holders-more" onClick={() => pushHash(stocksHash('stock', symbol, 'flows'))}>
        {us ? '수급 탭에서 내부자 거래와 옵션 보기' : '수급 탭에서 내부자 거래와 대차잔고 보기'}
      </button>
    </Card>
  );
}
