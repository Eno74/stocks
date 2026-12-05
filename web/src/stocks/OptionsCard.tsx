import { useEffect, useState } from 'react';
import { getStockOptions } from './api.ts';
import { Sparkline } from './MarketWeather.tsx';
import type { OptionSnapshot, StockOptions } from './model.ts';
import { dailyMove, daysBetween, moveRangeText, type OptionSummary, summarizeOptions, volPointsText, volText } from './options.ts';
import { formatPrice } from './stocks.ts';
import { Card, CardState } from '../ui/Card.tsx';

type State =
  | { symbol: string; kind: 'done'; data: StockOptions }
  | { symbol: string; kind: 'failed'; message: string };

/** The stored option metrics of symbol, read again on every tick: a US close adds a day. */
function useOptions(symbol: string, tick: number | null): State | null {
  const [state, setState] = useState<State | null>(null);
  useEffect(() => {
    void tick;
    let current = true;
    getStockOptions(symbol).then(
      (data) => { if (current) setState({ symbol, kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ symbol, kind: 'failed', message: err instanceof Error ? err.message : '옵션 지표를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [symbol, tick]);
  return state?.symbol === symbol ? state : null;
}

const SOURCE_NOTE =
  '야후 파이낸스 옵션 체인의 장 마감 호가(매수·매도 중간값)로 계산 · 내재변동성은 외가격 옵션에서 풀어 선도가격에서 읽고 30일 앞뒤 만기를 분산으로 보간한 연율 · ' +
  '스큐는 같은 30일의 델타 25 풋과 콜의 내재변동성 차이(양수면 하락 대비 수요가 큼) · 기대 변동 폭은 실적 발표일 다음 만기의 등가격 스트래들 ÷ 선도가격으로, ' +
  '그 만기까지 어느 쪽이든 움직일 폭이고 실적 밖의 날도 들어 있음 · 미국 거래일마다 뉴욕 20:30 뒤 한 번 저장';

/**
 * 옵션 지표 (미국): the 30-day at-the-money implied volatility, the 25-delta skew and the move the options
 * price through the next earnings, from the closing option quotes stored each US trading day, with their
 * trend over the stored year.
 */
export function OptionsCard({ symbol, tick }: { symbol: string; tick: number | null }) {
  const state = useOptions(symbol, tick);
  const data = state?.kind === 'done' ? state.data : null;
  const summary = data === null ? null : summarizeOptions(data.snapshots);

  return (
    <Card
      title="옵션 지표"
      className="stocks-options"
      meta={summary === null ? undefined : <span className="stocks-sub">{summary.last.date} 장 마감 기준</span>}
      summary={summary === null ? undefined : `IV ${volText(summary.last.iv)}`}
    >
      {state === null ? (
        <CardState kind="loading">옵션 지표를 불러오는 중입니다…</CardState>
      ) : state.kind === 'failed' ? (
        <CardState kind="error">옵션 지표를 가져오지 못함{state.message === '' ? '' : ` (${state.message})`}</CardState>
      ) : !state.data.covered ? (
        <CardState kind="empty">미국 종목만 옵션 지표를 모읍니다.</CardState>
      ) : summary === null ? (
        <p className="card-note">
          {state.data.tracked
            ? '아직 저장한 날이 없습니다. 미국 거래일 장 마감 뒤(뉴욕 20:30) 첫 지표를 저장합니다.'
            : '관심 종목의 옵션 지표만 모읍니다. ☆로 관심 종목에 넣으면 다음 미국 장 마감 뒤부터 저장합니다.'}
        </p>
      ) : (
        <OptionsBody summary={summary} snapshots={state.data.snapshots} tracked={state.data.tracked} />
      )}
      {state?.kind === 'done' && state.data.covered && <p className="stocks-source-note">{SOURCE_NOTE}</p>}
    </Card>
  );
}

function OptionsBody({ summary, snapshots, tracked }: { summary: OptionSummary; snapshots: readonly OptionSnapshot[]; tracked: boolean }) {
  const { last } = summary;
  const skews = snapshots.flatMap((s) => (s.skew === null ? [] : [{ date: s.date, value: s.skew }]));
  return (
    <div className="stocks-options-body">
      {!tracked && <p className="stocks-sub" role="status">관심 종목이 아니어서 더 저장하지 않습니다.</p>}
      <dl className="stocks-stats">
        <div>
          <dt>내재변동성 30일</dt>
          <dd>
            {volText(last.iv)}
            <span className="stocks-stat-why">
              하루 약 {moveRangeText(dailyMove(last.iv))}
              {summary.ivChange !== null && ` · 한 달 전보다 ${volPointsText(summary.ivChange)}`}
            </span>
            {summary.ivRank !== null && (
              <span className="stocks-stat-why">
                저장된 {summary.days}일 범위({volText(summary.ivLow)}~{volText(summary.ivHigh)})의 {Math.round(summary.ivRank * 100)}% 위치
              </span>
            )}
          </dd>
        </div>
        <div>
          <dt>스큐 (25Δ 풋 − 콜)</dt>
          <dd>
            {volPointsText(last.skew)}
            {summary.skewChange !== null && <span className="stocks-stat-why">한 달 전보다 {volPointsText(summary.skewChange)}</span>}
          </dd>
        </div>
        <div>
          <dt>실적까지 기대 변동</dt>
          <dd>
            <EarningsMove last={last} />
          </dd>
        </div>
      </dl>
      <div className="stocks-options-trend">
        <span className="stocks-sub">내재변동성 추이</span>
        <Sparkline points={snapshots.map((s) => ({ date: s.date, value: s.iv }))} what="30일 내재변동성" />
        {skews.length >= 2 && (
          <>
            <span className="stocks-sub">스큐 추이</span>
            <Sparkline points={skews} what="25델타 스큐" />
          </>
        )}
      </div>
    </div>
  );
}

function EarningsMove({ last }: { last: OptionSnapshot }) {
  if (last.earningsDate === null) return <span className="stocks-stat-why">90일 안 실적 발표일을 모릅니다</span>;
  const when = `${last.earningsDate}${last.earningsEstimated ? '(예상)' : ''} 실적 · D-${daysBetween(last.date, last.earningsDate)}`;
  if (last.move === null || last.moveExpiry === null) {
    return (
      <>
        —<span className="stocks-stat-why">{when} · 그 뒤 만기의 호가가 없어 계산하지 못함</span>
      </>
    );
  }
  return (
    <>
      {moveRangeText(last.move)}
      <span className="stocks-stat-why">약 ±{formatPrice(last.price * last.move, 'USD')} · {when}</span>
      <span className="stocks-stat-why">{last.moveExpiry} 만기({daysBetween(last.date, last.moveExpiry)}일) 스트래들</span>
    </>
  );
}
