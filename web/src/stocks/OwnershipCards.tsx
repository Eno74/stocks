// Domestic cards of the flows sub-tab that take the place of the US 13F and options cards: foreign
// ownership from the stored daily fundamentals and the lending balance from the stored flows.
import type { ReactNode } from 'react';
import { formatLargeAmount, formatPointChange } from '../lib/format.ts';
import { Card, CardState } from '../ui/Card.tsx';
import { flowsNote, type FlowsState, shortDate } from './FlowCard.tsx';
import { changeRate, foreignChange, formatShares } from './flows.ts';
import { Sparkline } from './MarketWeather.tsx';
import { formatRate, toneOf } from './stocks.ts';

/** The card body while the flows load, failed or have nothing for this symbol; null once there is data to show. */
function flowsGate(state: FlowsState | null, empty: boolean): ReactNode {
  if (state === null) return <CardState kind="loading">불러오는 중입니다…</CardState>;
  if (state.kind === 'failed') return <CardState kind="error">{state.message}</CardState>;
  const note = flowsNote(state.data);
  if (note !== null) return <p className="card-note">{note}</p>;
  if (empty) return <p className="card-note">아직 모은 자료가 없습니다. 매일 아침 전 거래일까지를 모읍니다.</p>;
  return null;
}

/** 외국인 보유율: the share of listed shares foreigners hold, its one- and three-month change and its line. */
export function ForeignOwnershipCard({ state }: { state: FlowsState | null }) {
  const rates = state?.kind === 'done' ? state.data.foreignRates : [];
  const last = rates.at(-1);
  const gate = flowsGate(state, last === undefined);
  return (
    <Card
      title="외국인 보유율"
      meta={last === undefined ? undefined : <span className="stocks-sub">{shortDate(last.date)} 기준 · 한국투자증권</span>}
      summary={last === undefined ? undefined : `${last.rate.toFixed(2)}%`}
    >
      {gate ?? (last !== undefined && (
        <>
          <dl className="stocks-stats is-three">
            <div>
              <dt>보유율</dt>
              <dd>{last.rate.toFixed(2)}%</dd>
            </div>
            {([['1개월', 30], ['3개월', 90]] as const).map(([label, days]) => {
              const change = foreignChange(rates, days);
              return (
                <div key={label}>
                  <dt>{label} 변화</dt>
                  <dd className={`stock-${toneOf(change)}`}>{formatPointChange(change)}</dd>
                </div>
              );
            })}
          </dl>
          <Sparkline points={rates.map(({ date, rate }) => ({ date, value: rate }))} what="외국인 보유율" />
          <p className="stocks-sub stocks-stats-note">상장 주식 중 외국인이 가진 비율 · 매일 아침 저장한 값</p>
        </>
      ))}
    </Card>
  );
}

/** 대차잔고: shares lent out (the stock available to short sellers) and its change over 5 and 20 trading days. */
export function LendingCard({ state }: { state: FlowsState | null }) {
  const lending = state?.kind === 'done' ? state.data.lending : null;
  const gate = flowsGate(state, lending === null);
  return (
    <Card
      title="대차잔고"
      meta={lending === null ? undefined : <span className="stocks-sub">{shortDate(lending.date)} 기준 · 한국투자증권</span>}
      summary={lending === null ? undefined : formatShares(lending.balance)}
    >
      {gate ?? (lending !== null && (
        <>
          <dl className="stocks-stats is-three">
            <div>
              <dt>잔고</dt>
              <dd>
                {formatShares(lending.balance)}
                {lending.value !== null && <small className="stocks-stat-why">{formatLargeAmount(lending.value, 'KRW')}</small>}
              </dd>
            </div>
            {([['5일', lending.change5d], ['20일', lending.change20d]] as const).map(([label, change]) => {
              const rate = changeRate(lending.balance, change);
              return (
                <div key={label}>
                  <dt>{label} 변화</dt>
                  <dd>
                    {change === null ? '—' : formatShares(change, true)}
                    {rate !== null && <small className="stocks-stat-why">{formatRate(rate)}</small>}
                  </dd>
                </div>
              );
            })}
          </dl>
          <p className="stocks-sub stocks-stats-note">빌려 간 주식(공매도 대기 물량) · 한 거래일 늦게 나옴</p>
        </>
      ))}
    </Card>
  );
}
