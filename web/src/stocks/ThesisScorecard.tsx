import { useEffect, useState } from 'react';
import { getThesisScorecard } from './api.ts';
import { countText, excessText, moveText } from './earningsReaction.ts';
import type { ThesisScore, ThesisScorecard } from './model.ts';
import { toneOf } from './stocks.ts';
import { hitRateText, scoreRows } from './theses.ts';
import { Card, CardState } from '../ui/Card.tsx';

type State = { kind: 'done'; card: ThesisScorecard } | { kind: 'failed'; message: string };

const NOTE = '판정된 가설(달성·기한 만료)만 셉니다. 수익률은 작성 시점 가격에서 판정 종가까지이고 하락 가설은 부호를 뒤집습니다(떨어지면 +). 지수는 국내 종목이 코스피(코스닥 상장이면 코스닥), 미국 종목이 S&P 500이며, 장 마감 뒤에 쓴 가설은 그날 지수 종가, 장 전·장중에 쓴 가설은 전 거래일 종가부터 판정일 종가까지 같은 방향으로 잽니다. 지수 대비는 그 차이(베타 조정 없음)이고, 판정 종가나 지수 종가가 없는 가설은 평균에서 빠집니다.';

/** 가설 성적표 card of the stocks home: the account's judged theses summed up. */
export function ThesisScorecardCard() {
  const [state, setState] = useState<State | null>(null);
  useEffect(() => {
    let current = true;
    getThesisScorecard().then(
      (card) => { if (current) setState({ kind: 'done', card }); },
      (err: unknown) => {
        if (current) setState({ kind: 'failed', message: err instanceof Error ? err.message : '가설 성적표를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, []);

  const card = state?.kind === 'done' ? state.card : null;
  return (
    <Card
      title="가설 성적표"
      className="stocks-scorecard"
      meta={card === null ? undefined : (
        <span className="stocks-sub">판정 {card.total.judged}건 · 진행 중 {card.open}건 · 취소 {card.canceled}건</span>
      )}
      summary={card === null || card.total.judged === 0 ? undefined : `적중률 ${hitRateText(card.total.hitRate)}`}
    >
      {state === null ? (
        <CardState kind="loading">가설 성적표를 계산하는 중입니다…</CardState>
      ) : state.kind === 'failed' ? (
        <CardState kind="error">{state.message}</CardState>
      ) : state.card.total.judged === 0 ? (
        <CardState kind="empty">
          아직 판정된 가설이 없습니다. 가설이 달성되거나 기한이 지나면 여기에 적중률과 지수 대비 수익률이 쌓입니다.
        </CardState>
      ) : (
        <ScorecardBody card={state.card} />
      )}
    </Card>
  );
}

function ScorecardBody({ card }: { card: ThesisScorecard }) {
  const { total } = card;
  return (
    <div className="stocks-scorecard-body">
      <dl className="stocks-stats">
        <div>
          <dt>적중률</dt>
          <dd>{hitRateText(total.hitRate)} <span className="stocks-sub">{total.achieved}/{total.judged}</span></dd>
        </div>
        <div>
          <dt>평균 수익률</dt>
          <dd className={`stock-${toneOf(total.meanReturn)}`}>{moveText(total.meanReturn)}</dd>
        </div>
        <div>
          <dt>지수 대비</dt>
          <dd className={`stock-${toneOf(total.meanExcess)}`}>{excessText(total.meanExcess)}</dd>
        </div>
        <div>
          <dt>지수보다 나음</dt>
          <dd>{countText(total.beat, total.indexed)}</dd>
        </div>
      </dl>
      <div className="stocks-table-wrap">
        <table className="stocks-table stocks-scorecard-table" aria-label="가설 성적표">
          <thead>
            <tr>
              <th scope="col">구분</th>
              <th scope="col">적중</th>
              <th scope="col">적중률</th>
              <th scope="col">평균 수익률</th>
              <th scope="col">지수</th>
              <th scope="col">지수 대비</th>
              <th scope="col">지수보다 나음</th>
            </tr>
          </thead>
          <tbody>
            {scoreRows(card).map((row) => (
              <tr key={row.key}>
                <th scope="row">{row.label}</th>
                <ScoreCells score={row.score} />
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="stocks-table-wrap">
        <table className="stocks-table stocks-scorecard-table stocks-scorecard-months" aria-label="달마다 판정된 가설">
          <thead>
            <tr>
              <th scope="col">판정한 달</th>
              {card.months.map((m) => <th key={m.key} scope="col" title={m.key}>{Number(m.key.slice(5, 7))}월</th>)}
            </tr>
          </thead>
          <tbody>
            <tr>
              <th scope="row">적중</th>
              {card.months.map((m) => <td key={m.key}>{countText(m.achieved, m.judged)}</td>)}
            </tr>
            <tr>
              <th scope="row">적중률</th>
              {card.months.map((m) => <td key={m.key}>{hitRateText(m.hitRate)}</td>)}
            </tr>
            <tr>
              <th scope="row">지수 대비</th>
              {card.months.map((m) => <td key={m.key} className={`stock-${toneOf(m.meanExcess)}`}>{excessText(m.meanExcess)}</td>)}
            </tr>
          </tbody>
        </table>
      </div>
      <p className="stocks-sub">{NOTE}</p>
    </div>
  );
}

function ScoreCells({ score }: { score: ThesisScore }) {
  return (
    <>
      <td>{countText(score.achieved, score.judged)}</td>
      <td>{hitRateText(score.hitRate)}</td>
      <td className={`stock-${toneOf(score.meanReturn)}`}>{moveText(score.meanReturn)}</td>
      <td>{moveText(score.meanIndex)}</td>
      <td className={`stock-${toneOf(score.meanExcess)}`}>{excessText(score.meanExcess)}</td>
      <td>{countText(score.beat, score.indexed)}</td>
    </>
  );
}
