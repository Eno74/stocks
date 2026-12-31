import { formatFixed } from '../lib/format.ts';
import { Card, CardState } from '../ui/Card.tsx';
import { LEVEL_NAME, LEVEL_TEXT, levelBasis, levelRate, levelShare, soldVerdict } from './marketLevel.ts';
import type { LevelPast, LevelSample, MarketLevel, MarketLevelState, MarketLevels } from './model.ts';

/**
 * 지금 지수 상태, on top of the strategy screen: where the S&P 500 and the KOSPI stand against their 200-day
 * average, and beside it what followed such month ends in the past and what selling at each of them did.
 * Shown only; nothing orders on it.
 */
export function MarketLevelCard({ read }: { read: { value: MarketLevels } | { error: string } | null }) {
  const levels = read !== null && 'value' in read ? read.value : null;
  return (
    <Card title="지금 지수 상태" meta="보기만 하는 표시 · 자동투자는 읽지 않음"
      summary={levels?.indices.map((l) => `${LEVEL_NAME[l.code]} ${l.state === null ? '자료 부족' : LEVEL_TEXT[l.state]}`).join(' · ')}>
      {read === null ? (
        <CardState kind="loading">지수 상태를 읽는 중입니다…</CardState>
      ) : 'error' in read ? (
        <CardState kind="error">{read.error}</CardState>
      ) : (
        <>
          <div className="level-indices">
            {read.value.indices.map((l) => <Level key={l.code} level={l} averageDays={read.value.averageDays} />)}
          </div>
          <Rules levels={read.value} />
        </>
      )}
    </Card>
  );
}

function Level({ level, averageDays }: { level: MarketLevel; averageDays: number }) {
  const { state, past } = level;
  return (
    <section className="level-index" aria-label={LEVEL_NAME[level.code]}>
      <div className="level-head">
        <h3>{LEVEL_NAME[level.code]}</h3>
        <span className="level-state">{state === null ? '자료 부족' : LEVEL_TEXT[state]}</span>
      </div>
      {state === null ? (
        <CardState kind="empty">
          {level.date === null
            ? '저장된 지수 일봉이 없어 상태를 내지 않았습니다.'
            : `${averageDays}일 평균을 낼 일봉이 모자라 상태를 내지 않았습니다(${averageDays}일 중 ${level.days}일, ${level.date}까지).`}
        </CardState>
      ) : (
        <>
          <p className="level-now">
            {averageDays}일 평균 대비 {levelRate(level.gap)} · 최근 1년 {levelRate(level.yearReturn)} · {level.date} 종가
          </p>
          {past === null ? (
            <CardState kind="empty">
              {level.pastStatus === 'failed'
                ? '과거 지수 일봉을 받지 못해 과거 성적이 없습니다. 다음 수집 때 다시 받습니다.'
                : level.pastStatus === 'pending'
                  ? '과거 지수 일봉을 아직 받지 않았습니다. 다음 일봉 수집 때 받습니다.'
                  : '과거 지수 일봉이 짧아 과거 성적을 내지 못했습니다.'}
            </CardState>
          ) : (
            <Past level={level} state={state} past={past} />
          )}
        </>
      )}
    </section>
  );
}

function Past({ level, state, past }: { level: MarketLevel; state: MarketLevelState; past: LevelPast }) {
  const name = LEVEL_TEXT[state];
  const verdict = soldVerdict(state, past);
  return (
    <>
      <table className="stocks-table level-table" aria-label={`${LEVEL_NAME[level.code]} ${name} 뒤 1년`}>
        <thead>
          <tr><th scope="col">그 뒤 1년</th><th scope="col">'{name}'이던 달</th><th scope="col">전체 평균</th></tr>
        </thead>
        <tbody>
          <tr><th scope="row">평균 수익률</th><td>{levelRate(past.same.mean)}</td><td>{levelRate(past.all.mean)}</td></tr>
          <tr><th scope="row">오른 비율</th><td>{levelShare(past.same.up)}</td><td>{levelShare(past.all.up)}</td></tr>
          <tr><th scope="row">표본</th><td><Sample sample={past.same} /></td><td><Sample sample={past.all} /></td></tr>
        </tbody>
      </table>
      <table className="stocks-table level-table" aria-label={`${LEVEL_NAME[level.code]} ${name}일 때마다 판 경우와 계속 든 경우`}>
        <thead>
          <tr><th scope="col">팔았다면</th><th scope="col">'{name}'마다 팔고 현금</th><th scope="col">계속 보유</th></tr>
        </thead>
        <tbody>
          <tr><th scope="row">연수익</th><td>{levelRate(past.sold.yearly)}</td><td>{levelRate(past.held.yearly)}</td></tr>
          <tr><th scope="row">최대 낙폭</th><td>{levelRate(past.sold.drawdown)}</td><td>{levelRate(past.held.drawdown)}</td></tr>
        </tbody>
      </table>
      {verdict !== null && <p className="level-verdict">{verdict}</p>}
      <p className="stocks-source-note">{levelBasis(level, past)}</p>
    </>
  );
}

function Sample({ sample }: { sample: LevelSample }) {
  return <>{sample.months}달<small>떨어진 시기 {sample.periods}번</small></>;
}

function Rules({ levels }: { levels: MarketLevels }) {
  const bases = new Set(levels.indices.flatMap((l) => (l.past === null ? [] : [l.past.dividends])));
  const over = formatFixed(levels.overheat * 100, 0);
  return (
    <ul className="stocks-source-note level-rules">
      <li>
        과열은 종가가 {levels.averageDays}일 평균보다 {over}% 넘게 높은 상태, 추세 꺾임은 평균보다 낮은 상태, 보통은 그 사이입니다. 상태
        이름은 앞으로 오르거나 내린다는 뜻이 아닙니다.
      </li>
      <li>
        과거 성적은 월말 종가로 잽니다. 그달까지의 자료로 상태를 정하고 다음 달부터 수익을 잽니다. 뒤 1년이 아직 지나지 않은 달은 표본에서
        뺐습니다. 최대 낙폭도 월말끼리 재서 달 중간의 하락은 빠집니다.
      </li>
      <li>
        1년 구간이 겹치는 달이 많아, 앞에서 센 달에서 12개월 이상 지난 달만 새로 세어 '떨어진 시기'로 적습니다. 이 횟수가 적으면 우연일 수
        있습니다.
      </li>
      {bases.size > 1 && <li>두 지수는 배당 기준이 달라(S&amp;P 500은 포함, 코스피는 제외) 수익률을 서로 견줄 수 없습니다.</li>}
      <li>PER이 과거에 견주어 어디인지는 없습니다. 키 없이 쓸 수 있고 이용이 허용된 지수 PER 자료를 찾지 못했습니다.</li>
    </ul>
  );
}
