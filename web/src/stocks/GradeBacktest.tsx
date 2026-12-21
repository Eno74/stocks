import { useEffect, useState } from 'react';
import { getGradeBacktest } from './api.ts';
import { caches } from '../lib/cache.ts';
import { backtestReturnText, backtestVerdict, correlationText, FACTOR_NAMES, tText } from './grades.ts';
import type { BacktestGrade, BacktestStat, GradeBacktest } from './model.ts';
import { useCached } from '../lib/useCached.ts';
import { Card, CardState } from '../ui/Card.tsx';
import { GradeChip } from './Grades.tsx';

const HORIZON_NAMES = ['1개월', '2개월', '3개월'] as const;
const HORIZONS = [0, 1, 2] as const;

function shareText(fraction: number | null): string {
  return fraction === null ? '—' : `${Math.round(fraction * 100)}%`;
}

/** One statistic of the foot rows: the mean, its t beside it, and the 95% interval and dates on hover. */
function StatCell({ stat, text }: { stat: BacktestStat; text(value: number | null): string }) {
  const title = stat.low === null || stat.high === null
    ? `매수일 ${stat.n}번`
    : `95% 구간 ${text(stat.low)} ~ ${text(stat.high)} · 매수일 ${stat.n}번`;
  return (
    <td title={title}>
      {text(stat.mean)}
      <span className="stocks-sub"> {tText(stat.t)}</span>
    </td>
  );
}

/** One row of the table: the excess over holding per horizon, the rest on hover. */
function GradeRow({ row, strong = false }: { row: BacktestGrade; strong?: boolean }) {
  return (
    <tr>
      <th scope="row"><GradeChip grade={row.grade} strong={strong} /></th>
      {HORIZONS.map((h) => (
        <td
          key={h}
          title={[
            `${row.count[h]}번`, `평균 ${backtestReturnText(row.mean[h])}`, `보유보다 나은 비율 ${shareText(row.hit[h])}`,
            tText(row.excessT[h]),
          ].filter((part) => part !== '').join(' · ')}
        >
          {backtestReturnText(row.excess[h], true)}
          <span className="stocks-sub"> {row.count[h]}</span>
        </td>
      ))}
    </tr>
  );
}

type BacktestState = { key: string; backtest: GradeBacktest } | { key: string; error: string };

/** The account's backtest; refetched when the newest grade date moves (after each daily run). */
function useGradeBacktest(): BacktestState | null {
  const grades = useCached(caches.stocksGrades).data;
  const key = grades === null ? '' : (grades.grades.map((g) => g.date).sort().at(-1) ?? '');
  const [state, setState] = useState<BacktestState | null>(null);
  useEffect(() => {
    let current = true;
    getGradeBacktest().then(
      (backtest) => { if (current) setState({ key, backtest }); },
      (err: unknown) => {
        if (current) setState({ key, error: err instanceof Error ? err.message : '백테스트를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [key]);
  return state?.key === key ? state : null;
}

/** 등급 백테스트 card of the stocks home: excess return of each grade over holding the whole list. */
export function GradeBacktestCard() {
  const state = useGradeBacktest();
  return (
    <Card title="등급 백테스트" meta={<span className="stocks-sub">관심 종목 · 워크포워드 · 그냥 보유와 비교</span>}>
      {state === null ? (
        <CardState kind="loading">백테스트를 계산하는 중입니다…</CardState>
      ) : 'error' in state ? (
        <CardState kind="error">{state.error}</CardState>
      ) : state.backtest.rebalances === 0 ? (
        <CardState kind="empty">아직 검증할 일봉이 없습니다. 관심 종목의 일봉이 1년 넘게 쌓이면 계산합니다.</CardState>
      ) : (
        <BacktestBody backtest={state.backtest} />
      )}
    </Card>
  );
}

function BacktestBody({ backtest }: { backtest: GradeBacktest }) {
  return (
    <div className="stocks-backtest">
      <p className="stocks-backtest-verdict">{backtestVerdict(backtest)}</p>
      <p className="stocks-sub">
        {backtest.symbols}종목 · {backtest.from} ~ {backtest.to} · {backtest.rebalances}번 매수 ·{' '}
        {backtest.basis === 'peers' ? '종목끼리 비교' : backtest.basis === 'history' ? '자기 지난 1년 대비' : '종목끼리·자기 과거 섞임'}
      </p>
      <div className="stocks-table-wrap">
        <table className="stocks-table stocks-backtest-table">
          <thead>
            <tr>
              <th scope="col">등급</th>
              {HORIZON_NAMES.map((name) => <th key={name} scope="col">{name} 초과</th>)}
            </tr>
          </thead>
          <tbody>
            {backtest.grades.map((row) => <GradeRow key={row.grade} row={row} />)}
            {/* US symbols only; a domestic list has no strong group. */}
            {backtest.strong.count[0] > 0 && <GradeRow row={backtest.strong} strong />}
          </tbody>
          <tfoot>
            <tr>
              <th scope="row">그냥 보유</th>
              {HORIZONS.map((h) => <td key={h}>{backtestReturnText(backtest.hold.mean[h])}</td>)}
            </tr>
            <tr>
              <th scope="row">순위 상관</th>
              {HORIZONS.map((h) => <StatCell key={h} stat={backtest.ic[h]} text={correlationText} />)}
            </tr>
            <tr>
              <th scope="row">최상 − 최하</th>
              {HORIZONS.map((h) => <StatCell key={h} stat={backtest.spread[h]} text={(v) => backtestReturnText(v, true)} />)}
            </tr>
          </tfoot>
        </table>
      </div>
      <p className="stocks-sub">
        등급이 나온 다음 거래일 종가에 사서 {backtest.horizons.join('·')}거래일 보유. 초과는 같은 날 등급이 있는 종목을 모두 같은
        비중으로 그냥 보유한 수익률과의 차이, 옆 숫자는 횟수. 강력 줄은 +2 가운데 점수 상위 5%(0.95 이상)인 미국 종목만 따로 잰
        것입니다. 순위 상관은 매수일마다 등급과 수익률의 순위 상관(종목 10개 이상인
        날), 최상 − 최하는 +2 등급 평균에서 −2 등급 평균을 뺀 값이고, 둘 다 매수일 평균과 t(2 이상이면 우연으로 보기 어려움)를
        적습니다. 세 기간 중 둘 이상에서 t가 2 이상이어야 차이가 있다고 봅니다. 요인은{' '}
        {backtest.factors.map((f) => FACTOR_NAMES[f]).join('·')}만: 등급이 쓰는 요인이 그것 하나이고, 참고 요인은 과거 기록이 수집
        이후뿐이라 넣지 못합니다.
      </p>
    </div>
  );
}
