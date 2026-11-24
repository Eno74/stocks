import { useEffect, useState } from 'react';
import { getStockGrade, getStockGradeHistory } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import {
  basisText,
  directionText,
  type FactorRow,
  factorSummary,
  GRADE_NAMES,
  gradeClass,
  gradeDistribution,
  gradeText,
  hysteresisText,
  monthTicks,
} from '../lib/grades.ts';
import type { GradePoint, StockGrade, StockGradeValue } from '../lib/model.ts';
import { marketOf } from '../lib/stocks.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus } from '../widgets/CacheStatus.tsx';
import { Card, CardState } from '../widgets/Card.tsx';

const ARROWS = { up: '↑', down: '↓', same: '→' } as const;

function shortDate(date: string): string {
  return `${Number(date.slice(5, 7))}/${Number(date.slice(8, 10))}`;
}

/** The account's grades by symbol; null before the first answer. */
export function useGrades(): { bySymbol: ReadonlyMap<string, StockGrade> | null } {
  const data = useCached(caches.stocksGrades).data;
  return { bySymbol: data === null ? null : new Map(data.grades.map((g) => [g.symbol, g] as const)) };
}

/** Board-4 chip: teal for favorable, orange for unfavorable, grey neutral. */
export function GradeChip({ grade, named = false }: { grade: StockGradeValue; named?: boolean }) {
  return (
    <span className={`stocks-grade stocks-grade-chip is-${gradeClass(grade)}`} title={GRADE_NAMES[grade]}>
      {gradeText(grade)}
      {named && <span className="stocks-grade-name">{GRADE_NAMES[grade]}</span>}
    </span>
  );
}

/** Arrow against the grade a month earlier, coloured like the grades (never the price colours). */
export function GradeDirection({ grade }: { grade: StockGrade }) {
  const text = directionText(grade);
  if (grade.direction === null) return <span className="stocks-sub">{text}</span>;
  return (
    <span className={`stocks-grade-dir is-${grade.direction}`} title={text}>
      <span aria-hidden="true">{ARROWS[grade.direction]}</span> {text}
    </span>
  );
}

/** Grade cell of the home holdings table. */
export function GradeCell({ grade }: { grade: StockGrade | undefined }) {
  return grade === undefined ? <span className="stocks-sub" title="아직 등급이 없습니다">—</span> : <GradeChip grade={grade.grade} />;
}

/** Segments sized by how many tracked symbols hold each grade, best on the left; empty grades are left out. */
function GradeDistribution({ grades }: { grades: readonly StockGrade[] }) {
  const steps = gradeDistribution(grades).filter((s) => s.count > 0);
  const summary = steps.map((s) => `${gradeText(s.grade)} ${s.count}개`).join(', ');
  return (
    <div className="stocks-grade-dist" role="img" aria-label={`등급 분포: ${summary}`}>
      {steps.map(({ grade, count }) => (
        <span
          key={grade}
          className={`stocks-grade is-${gradeClass(grade)}`}
          style={{ flexGrow: count }}
          title={`${gradeText(grade)} ${GRADE_NAMES[grade]}: ${count}개`}
        >
          {`${gradeText(grade)} · ${count}`}
        </span>
      ))}
    </div>
  );
}

/** Watchlist and holdings ranked by grade, with the distribution bar; a row opens the stock tab. */
export function GradeRanking({ selected, onOpen }: { selected: string | null; onOpen(symbol: string): void }) {
  const cached = useCached(caches.stocksGrades);
  const quotes = useCached(caches.stocksQuotes).data;
  const portfolio = useCached(caches.stocksPortfolio).data;
  const names = new Map<string, string>();
  for (const account of portfolio?.accounts ?? []) for (const h of account.holdings) names.set(h.symbol, h.name);
  for (const q of quotes ?? []) names.set(q.symbol, q.name);
  const grades = cached.data?.grades ?? [];

  return (
    <div className="stocks-grade-ranking">
      <CacheStatus cached={cached} label="등급" />
      {cached.data === null ? (
        <CardState kind={cached.error === null ? 'loading' : 'empty'}>
          {cached.error === null ? '등급을 불러오는 중입니다…' : '저장된 등급이 없습니다.'}
        </CardState>
      ) : grades.length === 0 ? (
        <CardState kind="empty">아직 등급이 없습니다. 관심·보유 종목의 일봉을 매일 장 마감 뒤 모은 다음 등급을 매깁니다.</CardState>
      ) : (
        <>
          <GradeDistribution grades={grades} />
          <ol className="stocks-rows stocks-grade-list" aria-label="등급 순위">
            {grades.map((g, index) => (
              <li key={g.symbol} className={`stocks-row${g.symbol === selected ? ' is-selected' : ''}`}>
                <span className="stocks-grade-rank">{index + 1}</span>
                <button type="button" className="stocks-row-pick" aria-pressed={g.symbol === selected} onClick={() => onOpen(g.symbol)}>
                  <span className="stocks-name">{names.get(g.symbol) ?? g.symbol}</span>
                  <span className="stocks-sub">{g.symbol} · {marketOf(g.symbol)} · {basisText(g)}</span>
                </button>
                <GradeDirection grade={g} />
                <GradeChip grade={g.grade} />
              </li>
            ))}
          </ol>
        </>
      )}
    </div>
  );
}

type HistoryState = { key: string; points: GradePoint[] } | { key: string; error: string };

/** One symbol's six-month history; refetched when the newest grade date moves. */
function useGradeHistory(symbol: string, date: string | null): HistoryState | null {
  const key = `${symbol}@${date ?? ''}`;
  const [state, setState] = useState<HistoryState | null>(null);
  useEffect(() => {
    if (date === null) return;
    let current = true;
    getStockGradeHistory(symbol).then(
      (h) => { if (current) setState({ key, points: h.points }); },
      (err: unknown) => {
        if (current) setState({ key, error: err instanceof Error ? err.message : '등급 기록을 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [symbol, date, key]);
  return state?.key === key ? state : null;
}

/** Six months of daily grades as one coloured cell per trading day, month starts marked. */
function GradeHistoryStrip({ points }: { points: readonly GradePoint[] }) {
  const ticks = monthTicks(points);
  const first = points[0];
  const last = points.at(-1);
  return (
    <figure className="stocks-grade-history">
      <div className="stocks-grade-strip" role="img" aria-label={`최근 6개월 등급 ${points.length}일, ${first?.date ?? ''}부터 ${last?.date ?? ''}까지`}>
        {points.map((p) => (
          <span key={p.date} className={`stocks-grade is-${gradeClass(p.grade)}`} title={`${p.date} ${gradeText(p.grade)}`} />
        ))}
      </div>
      <div className="stocks-grade-ticks" aria-hidden="true">
        {ticks.map((t) => (
          <span key={t.index} style={{ left: `${(t.index / points.length) * 100}%` }}>{t.label}</span>
        ))}
      </div>
    </figure>
  );
}

/** One symbol's grade: from the tracked list, or asked of the server (a preview for untracked symbols). */
export type SymbolGrade = { kind: 'loading'; asked: boolean } | { kind: 'done'; grade: StockGrade | null } | { kind: 'error'; message: string };

/** The grade of any symbol: a tracked one's from the cached list, any other's computed on request. */
export function useSymbolGrade(symbol: string | null): SymbolGrade {
  const cached = useCached(caches.stocksGrades);
  const listed = symbol === null ? undefined : cached.data?.grades.find((g) => g.symbol === symbol);
  // A symbol missing from the list (untracked, or the list failed) is asked of the server itself.
  const ask = symbol !== null && listed === undefined && (cached.data !== null || cached.error !== null);
  const [state, setState] = useState<{ symbol: string; result: SymbolGrade } | null>(null);
  useEffect(() => {
    if (!ask || symbol === null) return;
    let current = true;
    getStockGrade(symbol).then(
      (one) => { if (current) setState({ symbol, result: { kind: 'done', grade: one.grade } }); },
      (err: unknown) => {
        if (current) setState({ symbol, result: { kind: 'error', message: err instanceof Error ? err.message : '등급을 계산하지 못했습니다.' } });
      },
    );
    return () => { current = false; };
  }, [ask, symbol]);
  if (symbol === null) return { kind: 'done', grade: null };
  if (listed !== undefined) return { kind: 'done', grade: listed };
  if (!ask) return { kind: 'loading', asked: false };
  return state?.symbol === symbol ? state.result : { kind: 'loading', asked: true };
}

/** 종합 등급 card of the stock tab: grade, standing, change, each factor's result and the history. */
export function GradeCard({ symbol, state }: { symbol: string; state: SymbolGrade }) {
  const cached = useCached(caches.stocksGrades);
  const grade = state.kind === 'done' ? state.grade : null;
  const history = useGradeHistory(symbol, grade === null || grade.preview ? null : grade.date);

  return (
    <Card title="종합 등급" actions={grade === null ? undefined : <span className="stocks-sub">{shortDate(grade.date)} 종가 기준</span>}>
      <CacheStatus cached={cached} label="등급" />
      {state.kind === 'loading' ? (
        <CardState kind="loading">
          {state.asked ? '관심·보유 종목이 아니라 지금 등급을 계산하는 중입니다…' : '등급을 불러오는 중입니다…'}
        </CardState>
      ) : state.kind === 'error' ? (
        <CardState kind="error">{state.message}</CardState>
      ) : grade === null ? (
        <CardState kind="empty">이 종목은 아직 등급이 없습니다. 모멘텀에 일봉 253개가 필요해 상장 1년이 안 된 종목은 매기지 못합니다.</CardState>
      ) : (
        <GradeBody grade={grade} history={history} />
      )}
    </Card>
  );
}

/** One factor as a row: name, standing bar with its rank, key input and verdict; opens to the inputs in words. */
function FactorItem({ row }: { row: FactorRow }) {
  return (
    <li>
      <details className={`stocks-grade-factor is-${row.tone}`}>
        <summary title={row.detail}>
          <span className="stocks-grade-factor-name">{row.name}</span>
          {row.percentile === null ? (
            <>
              <span className="stocks-grade-factor-missing">{row.label}</span>
              <span className="stocks-grade-factor-value">{row.value}</span>
            </>
          ) : (
            <>
              <span className="stocks-grade-factor-standing">
                <span className="stocks-grade-factor-bar" aria-hidden="true">
                  <span className="stocks-grade-factor-fill" style={{ width: `${Math.max(4, row.percentile * 100)}%` }} />
                </span>
                <span className="stocks-grade-factor-rank">{row.rank}</span>
              </span>
              <span className="stocks-grade-factor-value">{row.value}</span>
              <span className="stocks-grade-factor-label">{row.label}</span>
            </>
          )}
        </summary>
        <p className="stocks-grade-factor-detail">{row.detail}</p>
      </details>
    </li>
  );
}

function GradeBody({ grade, history }: { grade: StockGrade; history: HistoryState | null }) {
  const factors = factorSummary(grade);
  return (
    <div className="stocks-grade-body">
      <div className="stocks-grade-head">
        <GradeChip grade={grade.grade} named />
        <div className="stocks-grade-facts">
          <span>{basisText(grade)} · 점수 {grade.score.toFixed(2)} · 요인 {factors.total}개 중 {factors.used}개 사용</span>
          {grade.preview ? <span className="stocks-sub">관심·보유 종목이 아니라 지난달 기록 없음</span> : <GradeDirection grade={grade} />}
          <span className="stocks-sub">{hysteresisText(grade)}</span>
        </div>
      </div>
      <ul className="stocks-grade-factors" aria-label="요인별 결과">
        {factors.rows.map((row) => <FactorItem key={row.factor} row={row} />)}
      </ul>
      <p className="stocks-sub stocks-grade-note">
        {factors.used < factors.total && '빠진 요인은 빼고 있는 요인만 같은 비중으로 씁니다. '}줄을 누르면 근거를 봅니다.
      </p>
      {grade.preview ? (
        <p className="stocks-sub stocks-grade-note">
          관심·보유 종목이 아니라 오늘 자료로 바로 계산한 등급입니다. 기록이 없어 히스테리시스 없이 점수 구간만으로 매겼고,
          관심 종목에 넣으면 매일 기록합니다.
        </p>
      ) : (
        <>
          <h3 className="stocks-grade-subhead">최근 6개월</h3>
          {history === null ? (
            <CardState kind="loading">등급 기록을 불러오는 중입니다…</CardState>
          ) : 'error' in history ? (
            <CardState kind="error">{history.error}</CardState>
          ) : history.points.length === 0 ? (
            <CardState kind="empty">저장된 등급 기록이 없습니다.</CardState>
          ) : (
            <GradeHistoryStrip points={history.points} />
          )}
        </>
      )}
    </div>
  );
}
