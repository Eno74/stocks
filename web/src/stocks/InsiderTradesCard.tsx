import { useEffect, useState } from 'react';
import { getStockInsiders } from './api.ts';
import type { StockCurrency, StockInsiderTrade, StockInsiderTrades } from './model.ts';
import { formatShares } from './flows.ts';
import { insiderCodeLabel, insiderNet, tradeCountText, windowLabel } from './insiderTrades.ts';
import { formatLargeAmount } from '../lib/format.ts';
import { formatPrice, marketOf, toneOf } from './stocks.ts';
import { formatTime } from '../ui/CacheStatus.tsx';
import { Card, CardState } from '../ui/Card.tsx';

export type InsidersState =
  | { symbol: string; kind: 'done'; data: StockInsiderTrades }
  | { symbol: string; kind: 'failed'; message: string };

/** Rows shown before "더 보기". */
const FIRST_ROWS = 15;
/** While filings are still being read the card asks again this often. */
const PENDING_POLL_MS = 10_000;

/**
 * The trades of symbol, read again on every tick, and every few seconds while the server is still reading
 * filings (the first fetch of a symbol, or a long one). A null symbol loads nothing.
 */
export function useInsiders(symbol: string | null, tick: number | null): InsidersState | null {
  const [state, setState] = useState<InsidersState | null>(null);
  const [poll, setPoll] = useState(0);
  const reading = state?.symbol === symbol && state.kind === 'done' &&
    state.data.tracked && (state.data.status === 'pending' || state.data.pending > 0);
  useEffect(() => {
    void tick;
    void poll;
    if (symbol === null) return;
    let current = true;
    getStockInsiders(symbol).then(
      (data) => { if (current) setState({ symbol, kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ symbol, kind: 'failed', message: err instanceof Error ? err.message : '내부자 거래를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [symbol, tick, poll]);
  // Each poll arms the next one while filings are still being read.
  useEffect(() => {
    void poll;
    if (!reading) return;
    const timer = window.setTimeout(() => setPoll((n) => n + 1), PENDING_POLL_MS);
    return () => window.clearTimeout(timer);
  }, [reading, poll]);
  return state?.symbol === symbol ? state : null;
}

/**
 * 내부자·대주주 거래: what officers, directors and large holders of a watchlist symbol bought and sold
 * (SEC Form 4, DART 임원ㆍ주요주주 소유상황보고서·대량보유상황보고서), with the net open-market buying.
 */
export function InsiderTradesCard({ symbol, tick }: { symbol: string; tick: number | null }) {
  const state = useInsiders(symbol, tick);
  const [openOnly, setOpenOnly] = useState(true);
  const [all, setAll] = useState(false);
  const source = marketOf(symbol) === 'US' ? 'SEC' : 'DART';
  const first = state?.kind === 'done' ? state.data.summaries[0] : undefined;

  return (
    <Card
      title="내부자·대주주 거래"
      className="stocks-insiders"
      summary={first === undefined || state?.kind !== 'done'
        ? undefined
        : `${windowLabel(first.days)} 순매수 ${formatLargeAmount(insiderNet(first).value, state.data.currency, true)}`}
      toolbar={
        /* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */
        <div className="stocks-segment" role="group" aria-label="거래 종류">
          <button type="button" aria-pressed={openOnly} onClick={() => setOpenOnly(true)}>장내 매매</button>
          <button type="button" aria-pressed={!openOnly} onClick={() => setOpenOnly(false)}>전체</button>
        </div>
      }
    >
      {state === null ? (
        <CardState kind="loading">내부자 거래를 불러오는 중입니다…</CardState>
      ) : state.kind === 'failed' ? (
        <CardState kind="error">내부자 거래를 가져오지 못함{state.message === '' ? '' : ` (${state.message})`}</CardState>
      ) : state.data.status === 'unconfigured' ? (
        <CardState kind="error">DART API 키가 서버에 없어 지분 공시를 읽지 못함</CardState>
      ) : !state.data.tracked ? (
        <p className="card-note">관심 종목의 거래만 모읍니다. ☆로 관심 종목에 넣으면 지난 1년 공시를 읽어 옵니다.</p>
      ) : state.data.status === 'pending' ? (
        <CardState kind="loading">{source}에서 지난 1년 지분 공시를 읽는 중입니다…</CardState>
      ) : state.data.status === 'nofiler' ? (
        <CardState kind="empty">{source}에 공시하는 회사가 아닙니다 (ETF·펀드 등).</CardState>
      ) : (
        <InsiderBody data={state.data} openOnly={openOnly} all={all} onAll={() => setAll(true)} />
      )}
      <p className="stocks-source-note">{sourceNote(source)}</p>
    </Card>
  );
}

function sourceNote(source: 'SEC' | 'DART'): string {
  return source === 'SEC'
    ? 'SEC Form 4의 주식 거래(파생상품 거래·정정 4/A 제외) · 장내 매매는 코드 P(매수)·S(매도)이고 요약은 이것만 셉니다 · 10b5-1은 미리 정해 둔 매매 계획에 따른 거래'
    : 'OpenDART 임원ㆍ주요주주 특정증권등 소유상황보고서와 주식등의 대량보유상황보고서의 세부변동내역(주식만, 신규 보고는 제외) · 세부 내역이 없는 보고서는 보고서의 순변동을 접수일에 적습니다 · 요약은 장내매수·장내매도만 셉니다';
}

function InsiderBody({ data, openOnly, all, onAll }: { data: StockInsiderTrades; openOnly: boolean; all: boolean; onAll: () => void }) {
  const trades = openOnly ? data.trades.filter((t) => t.openMarket) : data.trades;
  const shown = all ? trades : trades.slice(0, FIRST_ROWS);
  return (
    <div className="stocks-insiders-body">
      {data.status === 'failed' && (
        <p className="stocks-disclosure-stale" role="status">
          새 공시를 가져오지 못함{data.fetchedAt === null ? '' : ` · ${formatTime(Date.parse(data.fetchedAt))} 목록입니다`}.
        </p>
      )}
      {data.pending > 0 && <p className="stocks-sub" role="status">공시 {data.pending}건을 더 읽는 중입니다…</p>}
      <div className="stocks-table-wrap">
        <table className="stocks-table stocks-insiders-table" aria-label="장내 매매 요약">
          <thead>
            <tr>
              <th scope="col">장내 매매</th>
              <th scope="col">매수</th>
              <th scope="col">매도</th>
              <th scope="col">순매수 주식</th>
              <th scope="col">순매수 금액</th>
            </tr>
          </thead>
          <tbody>
            {data.summaries.map((s) => {
              const net = insiderNet(s);
              return (
                <tr key={s.days}>
                  <th scope="row">{windowLabel(s.days)}</th>
                  <td>{tradeCountText(s.buys, s.buyers)}</td>
                  <td>{tradeCountText(s.sells, s.sellers)}</td>
                  <td className={`stock-${toneOf(net.shares)}`}>{formatShares(net.shares, true)}</td>
                  <td className={`stock-${toneOf(net.value)}`} title={s.unpriced > 0 ? `단가가 없는 ${s.unpriced}건은 금액에서 빠졌습니다` : undefined}>
                    {formatLargeAmount(net.value, data.currency, true)}
                    {s.unpriced > 0 && <span className="stocks-reaction-note">단가 없음 {s.unpriced}건</span>}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      {trades.length === 0 ? (
        <CardState kind="empty">
          {openOnly && data.trades.length > 0 ? '지난 1년 장내 매매가 없습니다. 전체를 누르면 보상·행사·증여 등도 봅니다.' : '지난 1년 보고된 거래가 없습니다.'}
        </CardState>
      ) : (
        <div className="stocks-table-wrap">
          <table className="stocks-table stocks-insiders-table stocks-insiders-trades" aria-label="내부자·대주주 거래">
            <thead>
              <tr>
                <th scope="col">거래일</th>
                <th scope="col">누가</th>
                <th scope="col">무엇을</th>
                <th scope="col">수량</th>
                <th scope="col">단가</th>
                <th scope="col">거래 후 보유</th>
              </tr>
            </thead>
            <tbody>
              {shown.map((t) => <TradeRow key={`${t.filingId}|${t.date}|${t.code}|${t.shares}|${t.name}`} trade={t} currency={data.currency} />)}
            </tbody>
          </table>
        </div>
      )}
      {!all && trades.length > shown.length && (
        <button type="button" className="pill pill-quiet" onClick={onAll}>{trades.length - shown.length}건 더 보기</button>
      )}
    </div>
  );
}

function TradeRow({ trade, currency }: { trade: StockInsiderTrade; currency: StockCurrency }) {
  const signed = trade.side === 'buy' ? trade.shares : -trade.shares;
  return (
    <tr>
      <th scope="row">
        {trade.url === '' ? trade.date : (
          <a className="stocks-insiders-filing" href={trade.url} target="_blank" rel="noopener noreferrer" title={`${trade.filed} 공시 보기`}>
            {trade.date}
          </a>
        )}
      </th>
      <td>
        {trade.name}
        <span className="stocks-reaction-note">{trade.role}</span>
      </td>
      <td>
        {insiderCodeLabel(trade)}
        {trade.plan && <span className="stocks-reaction-note" title="Rule 10b5-1 매매 계획에 따른 거래">10b5-1</span>}
      </td>
      <td className={`stock-${toneOf(signed)}`}>{formatShares(signed, true)}</td>
      <td>{trade.price === null ? '—' : formatPrice(trade.price, currency)}</td>
      <td>{trade.ownedAfter === null ? '—' : formatShares(trade.ownedAfter)}</td>
    </tr>
  );
}
