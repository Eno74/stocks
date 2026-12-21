// The home page's 수급 section (GET /api/stocks/market-flows): investor and program trading of the two
// markets, the KOSPI200 futures, credit and forced sales, the dollar and the overseas ETFs' fund flows.
// Context only: neither the grades nor the trading engine read any of it.
import { type ReactNode, useEffect, useState } from 'react';
import { caches } from '../lib/cache.ts';
import { formatLargeAmount, formatSigned, MISSING } from '../lib/format.ts';
import { useCached } from '../lib/useCached.ts';
import { Card, CardState } from '../ui/Card.tsx';
import { getMarketFlows } from './api.ts';
import { shortDate } from './FlowCard.tsx';
import { formatFlowAmount, formatShares } from './flows.ts';
import {
  changeOver,
  formatContracts,
  INVESTOR_ROWS,
  latest,
  MARKET_LABEL,
  provisionalAt,
  rateOver,
  seriesOf,
  SOURCE_LABEL,
  statusOf,
  sumLast,
} from './marketFlows.ts';
import { Sparkline } from './MarketWeather.tsx';
import type { FlowMarket, MarketFlowId, MarketFlows, MarketFlowSeries, MarketFlowSourceId } from './model.ts';
import { sourceNote } from './sentiment.ts';
import { formatRate, toneOf } from './stocks.ts';

export type MarketFlowsState = { kind: 'done'; data: MarketFlows } | { kind: 'failed'; message: string };

/**
 * The stored market flows, read once and on every market refresh tick: during the session the server
 * refreshes the day's provisional figures when asked.
 */
export function useMarketFlows(): MarketFlowsState | null {
  const [state, setState] = useState<MarketFlowsState | null>(null);
  const tick = useCached(caches.stocksIndices).fetchedAt;
  useEffect(() => {
    void tick;
    let current = true;
    getMarketFlows().then(
      (data) => { if (current) setState({ kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ kind: 'failed', message: err instanceof Error ? err.message : '수급 자료를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [tick]);
  return state;
}

/** The card body while the flows load or failed; null once there is data. */
function gate(state: MarketFlowsState | null): ReactNode {
  if (state === null) return <CardState kind="loading">불러오는 중입니다…</CardState>;
  if (state.kind === 'failed') return <CardState kind="error">{state.message}</CardState>;
  return null;
}

/** Why a source's card has nothing, when its series are empty. */
function emptyNote(data: MarketFlows, source: MarketFlowSourceId, what: string): ReactNode {
  const note = sourceNote(statusOf(data, source));
  const why = note === null ? '아직 모은 자료가 없습니다.' : `${SOURCE_LABEL[source]}: ${note}.`;
  return <p className="card-note">{why} {what}</p>;
}

/** "12/18 기준 · 출처", with the store time when the newest figure is provisional. */
function asOf(series: MarketFlowSeries | null, source: MarketFlowSourceId): ReactNode {
  const last = series === null ? null : latest(series.history);
  if (last === null) return undefined;
  const provisional = provisionalAt(series);
  return (
    <span className="stocks-sub">
      {shortDate(last.date)} {provisional === null ? '기준' : `장중 잠정 ${provisional}`} · {SOURCE_LABEL[source]}
    </span>
  );
}

function MarketToggle({ market, onChange }: { market: FlowMarket; onChange(market: FlowMarket): void }) {
  return (
    // biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons
    <div className="stocks-segment" role="group" aria-label="시장">
      {(['KOSPI', 'KOSDAQ'] as const).map((m) => (
        <button key={m} type="button" aria-pressed={market === m} onClick={() => onChange(m)}>{MARKET_LABEL[m]}</button>
      ))}
    </div>
  );
}

/** A signed KRW amount cell, or a dash without the window. */
function AmountCell({ value }: { value: number | null }) {
  return <td className={value === null ? undefined : `stock-${toneOf(value)}`}>{value === null ? MISSING : formatFlowAmount(value)}</td>;
}

const WINDOWS = [1, 5, 20] as const;

/** 투자자별 순매수: the latest day and the 5- and 20-day sums of each investor type, institutions by kind. */
export function MarketInvestorsCard({ state }: { state: MarketFlowsState | null }) {
  const [market, setMarket] = useState<FlowMarket>('KOSPI');
  const data = state?.kind === 'done' ? state.data : null;
  const foreigner = data === null ? null : seriesOf(data, 'foreigner', market);
  const foreign5 = foreigner === null ? null : sumLast(foreigner.history, 5);
  return (
    <Card
      title="투자자별 순매수"
      meta={asOf(foreigner, 'toss')}
      summary={foreign5 === null ? undefined : `${MARKET_LABEL[market]} 외국인 5일 ${formatFlowAmount(foreign5)}`}
      toolbar={<MarketToggle market={market} onChange={setMarket} />}
    >
      {gate(state) ?? (data !== null && (foreigner === null || foreigner.history.length === 0
        ? emptyNote(data, 'toss', '장 마감 후 저녁에 확정치를 모읍니다.')
        : (
          <div className="stocks-table-wrap">
            <table className="stocks-table stocks-flow-table">
              <caption className="stocks-sub">{MARKET_LABEL[market]} 순매수 (거래대금)</caption>
              <thead>
                <tr>
                  <th scope="col">투자자</th>
                  {WINDOWS.map((n) => <th key={n} scope="col">{n === 1 ? '최근일' : `${n}일`}</th>)}
                </tr>
              </thead>
              <tbody>
                {INVESTOR_ROWS.map(({ kind, label, sub }) => {
                  const history = seriesOf(data, kind, market)?.history ?? [];
                  return (
                    <tr key={kind} className={sub ? 'stocks-flow-sub' : undefined}>
                      <th scope="row">{label}</th>
                      {WINDOWS.map((n) => <AmountCell key={n} value={sumLast(history, n)} />)}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )))}
      <p className="stocks-source-note">토스증권 시장 지표(한국거래소 투자자별 거래대금). 참고용 · 등급과 자동투자에 쓰지 않음</p>
    </Card>
  );
}

/** 프로그램 매매: arbitrage and non-arbitrage net buying of the market over the latest day, 5 and 20 days. */
export function ProgramTradingCard({ state }: { state: MarketFlowsState | null }) {
  const [market, setMarket] = useState<FlowMarket>('KOSPI');
  const data = state?.kind === 'done' ? state.data : null;
  const arb = data === null ? null : seriesOf(data, 'programArbitrage', market);
  const nonArb = data === null ? null : seriesOf(data, 'programNonArbitrage', market);
  const rows: readonly { label: string; history: { date: string; value: number }[] }[] = [
    { label: '차익', history: arb?.history ?? [] },
    { label: '비차익', history: nonArb?.history ?? [] },
  ];
  const nonArb5 = nonArb === null ? null : sumLast(nonArb.history, 5);
  return (
    <Card
      title="프로그램 매매"
      meta={asOf(nonArb, 'kis')}
      summary={nonArb5 === null ? undefined : `${MARKET_LABEL[market]} 비차익 5일 ${formatFlowAmount(nonArb5)}`}
      toolbar={<MarketToggle market={market} onChange={setMarket} />}
    >
      {gate(state) ?? (data !== null && (nonArb === null || nonArb.history.length === 0
        ? emptyNote(data, 'kis', '장 마감 후 모읍니다.')
        : (
          <>
            <div className="stocks-table-wrap">
              <table className="stocks-table stocks-flow-table">
                <caption className="stocks-sub">{MARKET_LABEL[market]} 순매수 (거래대금)</caption>
                <thead>
                  <tr>
                    <th scope="col">구분</th>
                    {WINDOWS.map((n) => <th key={n} scope="col">{n === 1 ? '최근일' : `${n}일`}</th>)}
                  </tr>
                </thead>
                <tbody>
                  {rows.map(({ label, history }) => (
                    <tr key={label}>
                      <th scope="row">{label}</th>
                      {WINDOWS.map((n) => <AmountCell key={n} value={sumLast(history, n)} />)}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <Sparkline points={nonArb.history} what="비차익 순매수" />
          </>
        )))}
      <p className="stocks-source-note">
        차익은 현선물 가격차 거래, 비차익은 그 밖의 바스켓 매매. 리밸런싱·헤지가 섞여 방향 신호로 쓰기 어렵습니다 · 한국투자증권
      </p>
    </Card>
  );
}

/** One stat of a stats list: label, value and an optional note. */
function Stat({ label, value, note, tone }: { label: string; value: string; note?: string | null; tone?: number | null }) {
  return (
    <div>
      <dt>{label}</dt>
      <dd className={tone == null ? undefined : `stock-${toneOf(tone)}`}>
        {value}
        {note != null && <small className="stocks-stat-why">{note}</small>}
      </dd>
    </div>
  );
}

function newestValue(series: MarketFlowSeries | null): number | null {
  return series === null ? null : (latest(series.history)?.value ?? null);
}

function signed(value: number | null, digits: 0 | 1 | 2): string {
  return value === null ? MISSING : formatSigned(value, digits);
}

/** 선물 미결제약정·베이시스: KOSPI200 futures open interest and the front month's basis after the close. */
export function FuturesCard({ state }: { state: MarketFlowsState | null }) {
  const data = state?.kind === 'done' ? state.data : null;
  const by = (id: MarketFlowId) => (data === null ? null : seriesOf(data, id));
  const oi = by('futuresOpenInterest');
  const front = by('futuresFrontOpenInterest');
  const basis = by('futuresBasis');
  const theory = by('futuresTheoreticalBasis');
  const gap = by('futuresGap');
  const oiNow = newestValue(oi);
  return (
    <Card title="코스피200 선물" meta={asOf(oi, 'kis')} summary={oiNow === null ? undefined : `미결제 ${formatContracts(oiNow)}`}>
      {gate(state) ?? (data !== null && (oi === null || oiNow === null
        ? emptyNote(data, 'kis', '거래일 장 마감 뒤(15:50~18:00) 한 번 기록합니다.')
        : (
          <>
            <dl className="stocks-stats is-three">
              <Stat label="미결제약정(전체)" value={formatContracts(oiNow)}
                note={`1일 ${signed(changeOver(oi.history, 1), 0)} · 5일 ${signed(changeOver(oi.history, 5), 0)}`} />
              <Stat label="근월물" value={newestValue(front) === null ? MISSING : formatContracts(newestValue(front) ?? 0)}
                note={front === null ? null : `1일 ${signed(changeOver(front.history, 1), 0)}`} />
              <Stat label="시장 베이시스" value={signed(newestValue(basis), 2)} tone={newestValue(basis)}
                note={`이론 ${signed(newestValue(theory), 2)} · 괴리율 ${newestValue(gap) === null ? MISSING : `${formatSigned(newestValue(gap) ?? 0, 2)}%`}`} />
            </dl>
            <Sparkline points={oi.history} what="선물 미결제약정" />
          </>
        )))}
      <p className="stocks-source-note">
        미결제약정 한 계약에는 매수·매도 양쪽이 있습니다. 시장 베이시스는 선물−코스피200, 이론 베이시스는 금리·배당을 넣은 값 · 한국투자증권
      </p>
    </Card>
  );
}

/** 신용·반대매매: the margin loan balance by market, uncollected money and the forced sales against it. */
export function CreditCard({ state }: { state: MarketFlowsState | null }) {
  const data = state?.kind === 'done' ? state.data : null;
  const by = (id: MarketFlowId, market: FlowMarket | '' = '') => (data === null ? null : seriesOf(data, id, market));
  const total = by('creditLoan');
  const totalNow = newestValue(total);
  const forced = by('forcedSale');
  const forcedNow = newestValue(forced);
  const krw = (v: number | null) => (v === null ? MISSING : formatLargeAmount(v, 'KRW'));
  const rate20 = total === null ? null : rateOver(total.history, 20);
  return (
    <Card title="신용·반대매매" meta={asOf(total, 'kofia')} summary={totalNow === null ? undefined : `신용융자 ${krw(totalNow)}`}>
      {gate(state) ?? (data !== null && (total === null || totalNow === null
        ? emptyNote(data, 'kofia', '공공데이터포털 키와 금융투자협회종합통계정보 활용신청이 있어야 모읍니다.')
        : (
          <>
            <dl className="stocks-stats is-three">
              <Stat label="신용융자 잔고" value={krw(totalNow)}
                note={`20일 ${rate20 === null ? MISSING : formatRate(rate20)}`} tone={rate20} />
              <Stat label="코스피" value={krw(newestValue(by('creditLoan', 'KOSPI')))} />
              <Stat label="코스닥" value={krw(newestValue(by('creditLoan', 'KOSDAQ')))} />
              <Stat label="위탁매매 미수금" value={krw(newestValue(by('unsettled')))} />
              <Stat label="반대매매" value={krw(forcedNow)}
                note={`미수금 대비 ${newestValue(by('forcedSaleShare'))?.toFixed(1) ?? MISSING}% · 5일 ${krw(forced === null ? null : sumLast(forced.history, 5))}`} />
              <Stat label="투자자예탁금" value={krw(newestValue(by('investorDeposit')))} />
            </dl>
            <Sparkline points={total.history} what="신용융자 잔고" />
          </>
        )))}
      <p className="stocks-source-note">
        반대매매는 미수금을 갚지 못해 팔린 금액만이며 신용융자 담보 부족 매도는 빠집니다. 영업일 하루 뒤 공개 · 금융투자협회 종합통계(금융위원회, 공공데이터포털)
      </p>
    </Card>
  );
}

/** 달러 지수: the ICE dollar index and the Fed's broad index with their 1- and 20-day changes. */
export function DollarCard({ state }: { state: MarketFlowsState | null }) {
  const data = state?.kind === 'done' ? state.data : null;
  const dxy = data === null ? null : seriesOf(data, 'dxy');
  const broad = data === null ? null : seriesOf(data, 'dollarBroad');
  const dxyNow = newestValue(dxy);
  const broadNow = newestValue(broad);
  return (
    <Card title="달러 지수" meta={asOf(dxy, 'yahoo')} summary={dxyNow === null ? undefined : `DXY ${dxyNow.toFixed(2)}`}>
      {gate(state) ?? (data !== null && (dxyNow === null && broadNow === null
        ? emptyNote(data, 'yahoo', '하루 두 번 모읍니다.')
        : (
          <>
            <dl className="stocks-stats is-three">
              <Stat label="DXY (ICE)" value={dxyNow === null ? MISSING : dxyNow.toFixed(2)}
                note={dxy === null ? null : `1일 ${signed(changeOver(dxy.history, 1), 2)} · 20일 ${signed(changeOver(dxy.history, 20), 2)}`} />
              <Stat label="광의 달러 (연준)" value={broadNow === null ? MISSING : broadNow.toFixed(2)}
                note={broad === null || broadNow === null ? sourceNote(statusOf(data, 'fred')) :
                  `${shortDate(latest(broad.history)?.date ?? '')} · 20일 ${signed(changeOver(broad.history, 20), 2)}`} />
            </dl>
            {dxy !== null && <Sparkline points={dxy.history} what="달러 지수" />}
          </>
        )))}
      <p className="stocks-source-note">
        DXY: Yahoo Finance(비공식) · 광의 달러: FRED DTWEXBGS, 주 단위 갱신. 원화 환산 수익에는 원/달러가 더 직접적입니다.
        This product uses the FRED® API but is not endorsed or certified by the Federal Reserve Bank of St. Louis.
      </p>
    </Card>
  );
}

/** 해외형 ETF 자금 흐름: listed shares and the estimated net creation of the strategies' overseas ETFs. */
export function EtfFlowsCard({ state }: { state: MarketFlowsState | null }) {
  const data = state?.kind === 'done' ? state.data : null;
  const shares = data?.series.filter((s) => s.id === 'etfShares') ?? [];
  const first = shares.find((s) => s.history.length > 0) ?? null;
  return (
    <Card title="해외형 ETF 자금 흐름" meta={asOf(first, 'kis')}>
      {gate(state) ?? (data !== null && (shares.length === 0
        ? <p className="card-note">자동투자 전략이 담는 해외형 ETF가 없습니다.</p>
        : first === null
          ? emptyNote(data, 'kis', '거래일 장 마감 뒤 상장좌수를 기록하기 시작합니다.')
          : (
            <div className="stocks-table-wrap">
              <table className="stocks-table stocks-flow-table">
                <caption className="stocks-sub">추정 순유입 = 상장좌수 변화 × 그날 NAV</caption>
                <thead>
                  <tr>
                    <th scope="col">ETF</th>
                    <th scope="col">상장좌수</th>
                    <th scope="col">5일</th>
                    <th scope="col">20일</th>
                  </tr>
                </thead>
                <tbody>
                  {shares.map((s) => {
                    const flow = data.series.find((f) => f.id === 'etfFlow' && f.symbol === s.symbol)?.history ?? [];
                    const now = newestValue(s);
                    const change5 = changeOver(s.history, 5);
                    return (
                      <tr key={s.symbol}>
                        <th scope="row">{s.name ?? s.symbol}</th>
                        <td>
                          {now === null ? MISSING : formatShares(now)}
                          {change5 !== null && <small className="stocks-stat-why">5일 {formatShares(change5, true)}</small>}
                        </td>
                        <AmountCell value={sumLast(flow, 5)} />
                        <AmountCell value={sumLast(flow, 20)} />
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )))}
      <p className="stocks-source-note">
        설정·환매는 상장좌수에 하루 이틀 늦게 반영되고 분할·병합은 따로 조정하지 않습니다 · 한국투자증권
      </p>
    </Card>
  );
}
