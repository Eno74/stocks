// Domestic cards of the flows sub-tab that take the place of the US 13F and options cards: foreign
// ownership from the stored daily fundamentals, and the lending balance, margin loans and the reported
// short position from the stored flows. Shown only: the trading engine reads none of them.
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

/** The balance and its 5- and 20-day changes, with the change's percent of the earlier balance. */
function BalanceStats({ balance, value, change5d, change20d, extra }: {
  balance: number;
  value: number | null;
  change5d: number | null;
  change20d: number | null;
  extra?: string;
}) {
  return (
    <dl className="stocks-stats is-three">
      <div>
        <dt>잔고</dt>
        <dd>
          {formatShares(balance)}
          {(value !== null || extra !== undefined) && (
            <small className="stocks-stat-why">{[value === null ? null : formatLargeAmount(value, 'KRW'), extra].filter(Boolean).join(' · ')}</small>
          )}
        </dd>
      </div>
      {([['5일', change5d], ['20일', change20d]] as const).map(([label, change]) => {
        const rate = changeRate(balance, change);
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
  );
}

/** 신용융자 잔고: shares bought on margin, its percent of the listed shares and its change. */
export function MarginCard({ state }: { state: FlowsState | null }) {
  const margin = state?.kind === 'done' ? state.data.margin : null;
  const unconfigured = state?.kind === 'done' && !state.data.creditConfigured && flowsNote(state.data) === null;
  const gate = flowsGate(state, margin === null);
  return (
    <Card
      title="신용융자 잔고"
      meta={margin === null ? undefined : <span className="stocks-sub">{shortDate(margin.date)} 기준 · 토스증권</span>}
      summary={margin === null ? undefined : formatShares(margin.balance)}
    >
      {unconfigured ? (
        <p className="card-note">신용잔고는 토스증권 Open API로 모읍니다. 서버에 토스증권 키가 있어야 합니다.</p>
      ) : gate ?? (margin !== null && (
        <>
          <BalanceStats balance={margin.balance} value={null} change5d={margin.change5d} change20d={margin.change20d}
            extra={margin.rate === null ? undefined : `상장주식의 ${margin.rate.toFixed(2)}%`} />
          <p className="stocks-sub stocks-stats-note">빚을 내 산 주식 · 자기신용과 유통금융 합계, 하루 늦게 나옴</p>
        </>
      ))}
    </Card>
  );
}

/** 공매도 순보유잔고: the summed reported short positions, their share of the listed shares and change. */
export function ShortPositionCard({ state }: { state: FlowsState | null }) {
  const position = state?.kind === 'done' ? state.data.shortPosition : null;
  const gate = flowsGate(state, position === null);
  return (
    <Card
      title="공매도 순보유잔고"
      meta={position === null ? undefined : <span className="stocks-sub">{shortDate(position.date)} 기준 · 한국거래소</span>}
      summary={position === null ? undefined : position.rate === null ? formatShares(position.balance) : `${position.rate.toFixed(2)}%`}
    >
      {gate ?? (position !== null && (
        <>
          <BalanceStats balance={position.balance} value={position.value} change5d={position.change5d} change20d={position.change20d}
            extra={position.rate === null ? undefined : `상장주식의 ${position.rate.toFixed(2)}%`} />
          <p className="stocks-sub stocks-stats-note">
            보고 기준(상장주식의 0.01% 또는 10억 원) 이상인 투자자의 잔고 합계 · 이틀 늦게 공개, ETF는 없음
          </p>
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
          <BalanceStats balance={lending.balance} value={lending.value} change5d={lending.change5d} change20d={lending.change20d} />
          <p className="stocks-sub stocks-stats-note">빌려 간 주식(공매도 대기 물량) · 한 거래일 늦게 나옴</p>
        </>
      ))}
    </Card>
  );
}
