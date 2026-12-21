import { Fragment, useEffect, useState } from 'react';
import { getStockFlows } from './api.ts';
import { formatFlowAmount } from './flows.ts';
import { INSTITUTION_ROWS } from './marketFlows.ts';
import type { InvestorFlowWindow, StockFlows } from './model.ts';
import { toneOf } from './stocks.ts';
import { Card, CardState } from '../ui/Card.tsx';

export type FlowsState =
  | { symbol: string; kind: 'done'; data: StockFlows }
  | { symbol: string; kind: 'failed'; message: string };

const INVESTORS: readonly { key: keyof Pick<InvestorFlowWindow, 'individual' | 'foreign' | 'institution'>; label: string }[] = [
  { key: 'foreign', label: '외국인' },
  { key: 'institution', label: '기관' },
  { key: 'individual', label: '개인' },
];

export function shortDate(date: string): string {
  return `${Number(date.slice(5, 7))}/${Number(date.slice(8, 10))}`;
}

/**
 * The stored flows of symbol, for the flows sub-tab's 수급, 외국인 보유율 and 대차잔고 cards, its key
 * figure and the right column's foreign ownership; null symbol loads nothing. The server collects once
 * a day before the open, so it loads once per symbol.
 */
export function useFlows(symbol: string | null): FlowsState | null {
  const [state, setState] = useState<FlowsState | null>(null);
  useEffect(() => {
    if (symbol === null) return;
    let current = true;
    getStockFlows(symbol).then(
      (data) => { if (current) setState({ symbol, kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ symbol, kind: 'failed', message: err instanceof Error ? err.message : '수급 자료를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [symbol]);
  return state?.symbol === symbol ? state : null;
}

/** Why a domestic flows card has nothing to show, or null when it has data to read. */
export function flowsNote(data: StockFlows): string | null {
  if (!data.configured) return '수급을 주는 증권사 연동이 없습니다. 서버에 한국투자증권 Open API 키가 있어야 모읍니다.';
  if (!data.tracked) return '관심 종목의 수급만 모읍니다. 관심 종목에 추가하면 다음 수집부터 보입니다.';
  return null;
}

/**
 * 수급 card: net buying of foreigners, institutions (and, under them, the seven kinds of institutions) and
 * individuals over 5 and 20 trading days and the share sold short. Foreign ownership, the lending and
 * margin loan balances and the reported short position have cards of their own.
 */
export function FlowCard({ state }: { state: FlowsState | null }) {
  const data = state?.kind === 'done' ? state.data : null;
  const newest = data?.investors.at(-1)?.to ?? data?.shortSales.at(-1)?.to;
  const foreign5 = data?.investors[0]?.foreign;
  const short5 = data?.shortSales[0]?.share;

  return (
    <Card
      title="수급"
      meta={newest === undefined ? undefined : <span className="stocks-sub">{shortDate(newest)}까지 · 한국투자증권</span>}
      summary={foreign5 !== undefined
        ? `외국인 5일 ${formatFlowAmount(foreign5)}`
        : short5 != null ? `공매도 ${short5.toFixed(1)}%` : undefined}
    >
      {state === null ? (
        <CardState kind="loading">불러오는 중입니다…</CardState>
      ) : state.kind === 'failed' ? (
        <CardState kind="error">{state.message}</CardState>
      ) : !state.data.covered ? (
        <CardState kind="empty">
          미국 종목은 투자자별 순매수·공매도·대차잔고를 주는 출처가 없습니다. 한국투자증권 Open API는 국내 종목만 다룹니다.
        </CardState>
      ) : flowsNote(state.data) !== null ? (
        <p className="card-note">{flowsNote(state.data)}</p>
      ) : state.data.investors.length === 0 && state.data.shortSales.length === 0 ? (
        <p className="card-note">아직 모은 자료가 없습니다. 매일 오전 7시에 전 거래일까지의 수급을 모읍니다.</p>
      ) : (
        <FlowBody data={state.data} />
      )}
    </Card>
  );
}

function FlowBody({ data }: { data: StockFlows }) {
  return (
    <>
      {data.investors.length > 0 && (
        <div className="stocks-table-wrap">
          <table className="stocks-table stocks-flow-table">
            <caption className="stocks-sub">순매수 (거래대금)</caption>
            <thead>
              <tr>
                <th scope="col">투자자</th>
                {data.investors.map((w) => <th key={w.days} scope="col">{w.days}일</th>)}
              </tr>
            </thead>
            <tbody>
              {INVESTORS.map(({ key, label }) => (
                <Fragment key={key}>
                  <tr>
                    <th scope="row">{label}</th>
                    {data.investors.map((w) => (
                      <td key={w.days} className={`stock-${toneOf(w[key])}`}>{formatFlowAmount(w[key])}</td>
                    ))}
                  </tr>
                  {key === 'institution' && data.investors.some((w) => w.institutions !== null) && INSTITUTION_ROWS.map((row) => (
                    <tr key={row.key} className="stocks-flow-sub">
                      <th scope="row">{row.label}</th>
                      {data.investors.map((w) => {
                        const v = w.institutions?.[row.key] ?? null;
                        return <td key={w.days} className={v === null ? undefined : `stock-${toneOf(v)}`}>{v === null ? '—' : formatFlowAmount(v)}</td>;
                      })}
                    </tr>
                  ))}
                </Fragment>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {data.shortSales.length > 0 && (
        <dl className="stocks-stats is-three">
          {data.shortSales.map((w) => (
            <div key={w.days} title={`${shortDate(w.from)}–${shortDate(w.to)} 공매도 거래량 ÷ 거래량`}>
              <dt>공매도 비중 {w.days}일</dt>
              <dd>{w.share === null ? '—' : `${w.share.toFixed(2)}%`}</dd>
            </div>
          ))}
        </dl>
      )}
      <p className="stocks-sub stocks-stats-note">전 거래일까지 · 공매도 비중은 거래량 기준</p>
    </>
  );
}
