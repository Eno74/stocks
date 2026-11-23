import { useEffect, useState } from 'react';
import { getStockFlows } from '../lib/api.ts';
import { changeRate, formatFlowAmount, formatShares } from '../lib/flows.ts';
import { formatMarketCap } from '../lib/fundamentals.ts';
import type { InvestorFlowWindow, StockFlows } from '../lib/model.ts';
import { formatRate, toneOf } from '../lib/stocks.ts';
import { Card, CardState } from '../widgets/Card.tsx';

type State =
  | { symbol: string; kind: 'done'; data: StockFlows }
  | { symbol: string; kind: 'failed'; message: string };

const INVESTORS: readonly { key: keyof Pick<InvestorFlowWindow, 'individual' | 'foreign' | 'institution'>; label: string }[] = [
  { key: 'foreign', label: '외국인' },
  { key: 'institution', label: '기관' },
  { key: 'individual', label: '개인' },
];

function shortDate(date: string): string {
  return `${Number(date.slice(5, 7))}/${Number(date.slice(8, 10))}`;
}

/**
 * 수급 card: net buying of foreigners, institutions and individuals over 5 and 20 trading days, the
 * share sold short and the lending balance. The server collects once a day before the open, so the
 * card loads once per symbol.
 */
export function FlowCard({ symbol }: { symbol: string }) {
  const [state, setState] = useState<State | null>(null);

  useEffect(() => {
    let current = true;
    getStockFlows(symbol).then(
      (data) => { if (current) setState({ symbol, kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ symbol, kind: 'failed', message: err instanceof Error ? err.message : '수급 자료를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [symbol]);

  const own = state?.symbol === symbol ? state : null;
  const data = own?.kind === 'done' ? own.data : null;
  const newest = data?.investors.at(-1)?.to ?? data?.shortSales.at(-1)?.to;

  return (
    <Card title="수급" actions={newest === undefined ? undefined : <span className="stocks-sub">{shortDate(newest)}까지</span>}>
      {own === null ? (
        <CardState kind="loading">불러오는 중입니다…</CardState>
      ) : own.kind === 'failed' ? (
        <CardState kind="error">{own.message}</CardState>
      ) : !own.data.covered ? (
        <CardState kind="empty">
          미국 종목은 투자자별 순매수·공매도·대차잔고를 주는 출처가 없습니다. 한국투자증권 Open API는 국내 종목만 다룹니다.
        </CardState>
      ) : !own.data.configured ? (
        <p className="card-note">수급을 주는 증권사 연동이 없습니다. 서버에 한국투자증권 Open API 키가 있어야 모읍니다.</p>
      ) : !own.data.tracked ? (
        <p className="card-note">관심·보유 종목의 수급만 모읍니다. 관심 종목에 추가하면 다음 수집부터 보입니다.</p>
      ) : own.data.investors.length === 0 && own.data.shortSales.length === 0 && own.data.lending === null ? (
        <p className="card-note">아직 모은 자료가 없습니다. 매일 오전 7시에 전 거래일까지의 수급을 모읍니다.</p>
      ) : (
        <FlowBody data={own.data} />
      )}
    </Card>
  );
}

function FlowBody({ data }: { data: StockFlows }) {
  const lending = data.lending;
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
                <tr key={key}>
                  <th scope="row">{label}</th>
                  {data.investors.map((w) => (
                    <td key={w.days} className={`stock-${toneOf(w[key])}`}>{formatFlowAmount(w[key])}</td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <dl className="stocks-stats is-three">
        {data.shortSales.map((w) => (
          <div key={w.days} title={`${shortDate(w.from)}–${shortDate(w.to)} 공매도 거래량 ÷ 거래량`}>
            <dt>공매도 비중 {w.days}일</dt>
            <dd>{w.share === null ? '—' : `${w.share.toFixed(2)}%`}</dd>
          </div>
        ))}
        {lending !== null && (
          <div>
            <dt>대차잔고 {shortDate(lending.date)}</dt>
            <dd>
              {formatShares(lending.balance)}
              {lending.value !== null && <small className="stocks-stat-why">{formatMarketCap(lending.value, 'KRW')}</small>}
            </dd>
          </div>
        )}
      </dl>
      {lending !== null && (
        <dl className="stocks-stats is-three">
          {([['5일', lending.change5d], ['20일', lending.change20d]] as const).map(([label, change]) => {
            const rate = changeRate(lending.balance, change);
            return (
              <div key={label}>
                <dt>대차잔고 {label} 변화</dt>
                <dd>
                  {change === null ? '—' : formatShares(change, true)}
                  {rate !== null && <small className="stocks-stat-why">{formatRate(rate)}</small>}
                </dd>
              </div>
            );
          })}
        </dl>
      )}
      <p className="stocks-sub stocks-stats-note">
        한국투자증권 · 전 거래일까지 · 공매도 비중은 거래량 기준 · 대차잔고는 빌려 간 주식(공매도 대기 물량)
      </p>
    </>
  );
}
