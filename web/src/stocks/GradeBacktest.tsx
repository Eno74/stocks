import { useEffect, useState } from 'react';
import { getGradeBacktest } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import { backtestReturnText, backtestVerdict, FACTOR_NAMES, gradeText } from '../lib/grades.ts';
import type { BacktestScale, GradeBacktest } from '../lib/model.ts';
import { useCached } from '../lib/useCached.ts';
import { Card, CardState } from '../widgets/Card.tsx';
import { GradeChip } from './Grades.tsx';

const HORIZON_NAMES = ['1개월', '2개월', '3개월'] as const;
const HORIZONS = [0, 1, 2] as const;

function shareText(fraction: number | null): string {
  return fraction === null ? '—' : `${Math.round(fraction * 100)}%`;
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
  const [steps, setSteps] = useState<7 | 5>(7);
  return (
    <Card
      title="등급 백테스트"
      meta={<span className="stocks-sub">관심·보유 종목 · 워크포워드 · 그냥 보유와 비교</span>}
      actions={
        /* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */
        <div className="stocks-segment" role="group" aria-label="등급 단계">
          <button type="button" aria-pressed={steps === 7} onClick={() => setSteps(7)}>7단계</button>
          <button type="button" aria-pressed={steps === 5} onClick={() => setSteps(5)}>5단계</button>
        </div>
      }
    >
      {state === null ? (
        <CardState kind="loading">백테스트를 계산하는 중입니다…</CardState>
      ) : 'error' in state ? (
        <CardState kind="error">{state.error}</CardState>
      ) : state.backtest.rebalances === 0 ? (
        <CardState kind="empty">아직 검증할 일봉이 없습니다. 관심·보유 종목의 일봉이 1년 넘게 쌓이면 계산합니다.</CardState>
      ) : (
        <BacktestBody backtest={state.backtest} scale={state.backtest.scales[steps === 7 ? 0 : 1]} />
      )}
    </Card>
  );
}

function BacktestBody({ backtest, scale }: { backtest: GradeBacktest; scale: BacktestScale }) {
  const top = (scale.steps - 1) / 2;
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
            {scale.grades.map((row) => (
              <tr key={row.grade}>
                <th scope="row">
                  <GradeChip grade={row.grade} />
                  {Math.abs(row.grade) === top && top === 2 && (
                    <span className="stocks-sub"> {gradeText(row.grade > 0 ? 3 : -3)} 포함</span>
                  )}
                </th>
                {HORIZONS.map((h) => (
                  <td key={h} title={`${row.count[h]}번 · 평균 ${backtestReturnText(row.mean[h])} · 보유보다 나은 비율 ${shareText(row.hit[h])}`}>
                    {backtestReturnText(row.excess[h], true)}
                    <span className="stocks-sub"> {row.count[h]}</span>
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
          <tfoot>
            <tr>
              <th scope="row">그냥 보유</th>
              {HORIZONS.map((h) => <td key={h}>{backtestReturnText(backtest.hold.mean[h])}</td>)}
            </tr>
            <tr>
              <th scope="row">순서</th>
              {HORIZONS.map((h) => {
                const ordered = scale.ordered[h];
                const spread = scale.spread[h];
                return (
                  <td key={h} title={spread === null ? undefined : `최상·최하 차이 ${backtestReturnText(spread, true)}`}>
                    {ordered === null ? '판정 불가' : ordered ? '맞음' : '깨짐'}
                  </td>
                );
              })}
            </tr>
          </tfoot>
        </table>
      </div>
      <p className="stocks-sub">
        등급이 나온 다음 거래일 종가에 사서 {backtest.horizons.join('·')}거래일 보유. 초과는 같은 날 등급이 있는 종목을 모두 같은
        비중으로 그냥 보유한 수익률과의 차이, 옆 숫자는 횟수. 관측 20번 미만인 등급은 순서 판정에서 뺍니다. 요인은{' '}
        {backtest.factors.map((f) => FACTOR_NAMES[f]).join('·')}만: 어닝 리비전·밸류·퀄리티는 컨센서스·재무 지표 기록이 수집
        이후뿐이고 수급은 출처가 없습니다.
      </p>
    </div>
  );
}
