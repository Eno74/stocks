import { useEffect, useState } from 'react';
import { getStockEarningsReactions } from './api.ts';
import type { EarningsReaction, ReactionStat, StockEarningsReactions } from './model.ts';
import { anyMeasured, countText, excessText, moveText, REACTION_INDEX_NAMES, releaseTiming } from './earningsReaction.ts';
import { toneOf } from './stocks.ts';
import { Card, CardState } from '../ui/Card.tsx';

type State =
  | { symbol: string; kind: 'done'; data: StockEarningsReactions }
  | { symbol: string; kind: 'failed'; message: string };

/** The reactions of symbol, read again on every tick: a new daily close extends the newest release. */
function useEarningsReactions(symbol: string, tick: number | null): State | null {
  const [state, setState] = useState<State | null>(null);
  useEffect(() => {
    void tick;
    let current = true;
    getStockEarningsReactions(symbol).then(
      (data) => { if (current) setState({ symbol, kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ symbol, kind: 'failed', message: err instanceof Error ? err.message : '실적 반응을 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [symbol, tick]);
  return state?.symbol === symbol ? state : null;
}

/**
 * 실적 발표 후 주가 반응: how the price moved 1, 5 and 20 trading days after each past earnings release,
 * next to the market index over the same sessions, and the averages over those releases.
 */
export function EarningsReactionCard({ symbol, tick }: { symbol: string; tick: number | null }) {
  const state = useEarningsReactions(symbol, tick);
  const data = state?.kind === 'done' ? state.data : null;
  const index = data === null ? null : REACTION_INDEX_NAMES[data.index];
  const five = data?.stats.find((s) => s.days === 5);

  return (
    <Card
      title="실적 발표 후 주가 반응"
      className="stocks-reaction"
      meta={index === null ? undefined : <span className="stocks-sub">{index} 대비 · 거래일 기준</span>}
      summary={five?.mean == null ? undefined : `5일 평균 ${moveText(five.mean)}`}
    >
      {state === null ? (
        <CardState kind="loading">실적 발표일과 일봉으로 계산하는 중입니다…</CardState>
      ) : state.kind === 'failed' ? (
        <CardState kind="error">실적 반응을 가져오지 못함{state.message === '' ? '' : ` (${state.message})`}</CardState>
      ) : state.data.status === 'unconfigured' ? (
        <CardState kind="error">DART API 키가 서버에 없어 실적 발표일을 모릅니다</CardState>
      ) : state.data.status === 'nofiler' ? (
        <CardState kind="empty">실적을 공시하는 회사가 아닙니다 (ETF·펀드 등).</CardState>
      ) : state.data.releases.length === 0 ? (
        <CardState kind="empty">최근 3년 공시에서 지난 실적 발표를 찾지 못했습니다.</CardState>
      ) : !anyMeasured(state.data.releases) ? (
        <p className="card-note">
          저장된 일봉이 없어 반응을 잴 수 없습니다. 관심 종목에 넣으면 다음 일봉 수집부터 잽니다.
        </p>
      ) : (
        <ReactionTables data={state.data} indexName={index ?? ''} />
      )}
      <p className="stocks-source-note">{sourceNote(data)}</p>
    </Card>
  );
}

function sourceNote(data: StockEarningsReactions | null): string {
  const dates = data?.source === 'edgar'
    ? 'SEC EDGAR 8-K 실적 공시(Item 2.02) 접수 시각으로 장 시작 전·장중이면 그날, 장 마감 후면 다음 거래일이 첫 반응일'
    : 'OpenDART 분기마다 첫 (잠정)실적 공시(없으면 정기보고서) 접수일. 시각을 주지 않아 그날을 첫 반응일로 봅니다';
  const prices = new Set(data?.releases.map((r) => r.prices) ?? []);
  const priceNote = [
    prices.has('yahoo') ? '야후 수정 종가(분할·배당 반영)' : null,
    prices.has('toss') ? '토스 일봉 종가' : null,
  ].filter((s) => s !== null).join(', ');
  return `${dates} · 기준은 첫 반응일 전 거래일 종가${priceNote === '' ? '' : ` · ${priceNote}`} · 지수 대비는 같은 날짜 사이 지수 수익률을 뺀 값(베타 조정 없음) · 과거 반응이 다음 반응을 보장하지 않습니다`;
}

function ReactionTables({ data, indexName }: { data: StockEarningsReactions; indexName: string }) {
  const measured = Math.max(0, ...data.stats.map((s) => s.count));
  const statRows: readonly { label: string; cell: (s: ReactionStat) => { text: string; tone?: number | null } }[] = [
    { label: '평균', cell: (s) => ({ text: moveText(s.mean), tone: s.mean }) },
    { label: '중앙값', cell: (s) => ({ text: moveText(s.median), tone: s.median }) },
    { label: '평균 움직임 (±)', cell: (s) => ({ text: s.meanAbs === null ? '—' : moveText(s.meanAbs).replace('+', '±') }) },
    { label: '오른 횟수', cell: (s) => ({ text: countText(s.up, s.count) }) },
    { label: `${indexName} 대비 평균`, cell: (s) => ({ text: excessText(s.meanExcess), tone: s.meanExcess }) },
    { label: `${indexName}보다 나음`, cell: (s) => ({ text: countText(s.beat, s.excessCount) }) },
  ];

  return (
    <div className="stocks-reaction-body">
      <div className="stocks-table-wrap">
        <table className="stocks-table stocks-reaction-table" aria-label="실적 발표 후 반응 요약">
          <thead>
            <tr>
              <th scope="col">최근 {measured}번</th>
              {data.horizons.map((days) => <th key={days} scope="col">{days}거래일</th>)}
            </tr>
          </thead>
          <tbody>
            {statRows.map(({ label, cell }) => (
              <tr key={label}>
                <th scope="row">{label}</th>
                {data.stats.map((s) => {
                  const { text, tone } = cell(s);
                  return <td key={s.days} className={tone === undefined ? undefined : `stock-${toneOf(tone)}`}>{text}</td>;
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="stocks-table-wrap">
        <table className="stocks-table stocks-reaction-table" aria-label="실적 발표별 반응">
          <thead>
            <tr>
              <th scope="col">발표일</th>
              {data.horizons.map((days) => <th key={days} scope="col">{days}거래일</th>)}
            </tr>
          </thead>
          <tbody>
            {data.releases.map((r) => <ReleaseRow key={r.date} release={r} horizons={data.horizons} indexName={indexName} />)}
          </tbody>
        </table>
      </div>
      <p className="stocks-sub">칸 위 숫자는 주가 수익률, 아래는 {indexName} 대비 차이입니다. 칸에 올리면 기준 종가 날짜가 보입니다.</p>
    </div>
  );
}

function ReleaseRow({ release, horizons, indexName }: { release: EarningsReaction; horizons: readonly number[]; indexName: string }) {
  return (
    <tr>
      <th scope="row">
        {release.date}
        <span className="stocks-reaction-note">{releaseTiming(release)}</span>
      </th>
      {release.base === null ? (
        <td colSpan={horizons.length} className="stocks-sub">그때 저장된 일봉이 없습니다</td>
      ) : (
        horizons.map((days, h) => {
          const m = release.moves[h] ?? null;
          return m === null ? (
            <td key={days} className="stocks-sub" title="아직 그 거래일 종가가 없습니다">…</td>
          ) : (
            <td key={days} title={`${release.base} 종가 → ${m.date} 종가 · ${indexName} ${moveText(m.index)}`}>
              <span className={`stock-${toneOf(m.change)}`}>{moveText(m.change)}</span>
              <span className="stocks-reaction-note">{excessText(m.excess)}</span>
            </td>
          );
        })
      )}
    </tr>
  );
}
