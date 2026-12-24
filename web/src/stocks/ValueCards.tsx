// The value sub-tab's cards beside the multiple bands that read the same answer (GET /api/stocks/valuation):
// 밸류 요약 (where the multiples stand, with the dividend yield and the grade's value factor) and 재무 (the
// filed quarters as a table).
import type { ReactNode } from 'react';
import { MISSING } from '../lib/format.ts';
import { Card, CardState } from '../ui/Card.tsx';
import {
  FINANCIAL_ROWS,
  FINANCIAL_UNIT,
  financialCell,
  financialChange,
  financialChangeText,
  financialColumns,
  financialValue,
  yearEarlier,
} from './financials.ts';
import { fundamentalsBasis } from './fundamentals.ts';
import type { GradeFactor, StockFundamentals, StockValuation } from './model.ts';
import { toneOf } from './stocks.ts';
import { hasMultiples, multipleRows, rankText } from './valuation.ts';
import { VALUATION_SOURCE_NOTE, type ValuationState } from './ValuationCard.tsx';

/** The card body while the statements load, failed or are not there; null once there are quarters to show. */
function valuationGate(state: ValuationState | null): ReactNode {
  if (state === null) return <CardState kind="loading">공시 재무를 불러오는 중입니다…</CardState>;
  if (state.kind === 'failed') return <CardState kind="error">공시 재무를 가져오지 못함{state.message === '' ? '' : ` (${state.message})`}</CardState>;
  const data = state.data;
  if (data.status === 'unconfigured') return <CardState kind="error">DART API 키가 서버에 없어 국내 재무를 모릅니다</CardState>;
  if (!data.tracked) return <p className="card-note">관심 종목만 공시 재무를 받습니다. ☆로 관심 종목에 넣으면 보입니다.</p>;
  if (data.status === 'pending') return <CardState kind="loading">공시 재무를 받는 중입니다…</CardState>;
  if (data.statements.length === 0) return <CardState kind="empty">공시 재무가 없습니다 (ETF·우선주·해외 상장사 등).</CardState>;
  return null;
}

/**
 * 밸류 요약: PER and PBR now and where they stand in their five-year band, the dividend yield, and the
 * grade's value factor (earnings yield ranked among the peers). Each figure says what it is measured on
 * (multipleRows): the header's PER is a year's results, this one the last four quarters'.
 */
export function ValueSummaryCard({ valuation, fundamentals, factors, reportsHref }: {
  valuation: ValuationState | null;
  fundamentals: StockFundamentals | null;
  factors: readonly GradeFactor[] | null;
  /** Where the broker reports (opinions and target prices) of the symbol are read. */
  reportsHref: string;
}) {
  const data: StockValuation | null = valuation?.kind === 'done' ? valuation.data : null;
  const latest = fundamentals?.latest ?? null;
  const waiting = valuation === null || (data?.tracked === true && data.status === 'pending');
  const rows = multipleRows(data, waiting, latest);
  const basis = latest === null ? null : fundamentalsBasis(latest);
  const dividend = latest?.dividendYield ?? null;
  const value = factors?.find((f) => f.id === 'value');
  const valueRank = value?.status === 'ok' && value.percentile !== null ? rankText(value.percentile) : null;
  const per = rows[0];

  return (
    <Card
      title="밸류 요약"
      meta={
        <>
          <span className="stocks-sub">등급의 밸류 요인 · 5년 위치</span>
          <a className="card-meta-link" href={reportsHref}>증권사 리포트</a>
        </>
      }
      summary={per === undefined || !/\d/.test(per.current) ? undefined : `PER ${per.current}(${per.basis}) · ${per.position}`}
    >
      {valuation === null && fundamentals === null ? (
        <CardState kind="loading">불러오는 중입니다…</CardState>
      ) : (
        <>
          <div className="stocks-table-wrap">
            <table className="stocks-table" aria-label="밸류 요약">
              <thead>
                <tr>
                  <th scope="col">지표</th>
                  <th scope="col">현재</th>
                  <th scope="col">5년 위치</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => (
                  <tr key={row.id}>
                    <th scope="row">{row.label}{row.basis !== '' && <small className="stocks-basis">{row.basis}</small>}</th>
                    <td>{row.current}</td>
                    <td>{row.position}</td>
                  </tr>
                ))}
                <tr>
                  <th scope="row">배당수익률{dividend !== null && basis !== null && <small className="stocks-basis">{basis.dividendYield}</small>}</th>
                  <td>{dividend === null ? MISSING : `${dividend.toFixed(1)}%`}</td>
                  <td title="배당수익률의 과거 값은 저장하지 않습니다">{MISSING}</td>
                </tr>
              </tbody>
            </table>
          </div>
          {value !== undefined && valueRank !== null && (
            <p className="stocks-sub">
              등급의 밸류 요인: 이익수익률이 비교군 {valueRank}(위일수록 쌈){value.graded ? '' : ' · 이 종목 등급에는 참고로만 씀'}
            </p>
          )}
          <p className="stocks-source-note">5년 위치는 멀티플 밴드의 지난 5년 거래일 값 가운데 지금 값의 순위
            {basis !== null && hasMultiples(data) && ` · 위쪽 머리글의 PER은 ${basis.per} 기준이라 이 표와 다릅니다`}
          </p>
        </>
      )}
    </Card>
  );
}

/**
 * 재무: revenue, operating and net income, operating margin and ROE of the filed quarters, as the
 * three fiscal years before the newest one and the newest year's quarters, each over the trailing
 * twelve months, with the change against the same quarter a year before.
 */
export function FinancialsCard({ state }: { state: ValuationState | null }) {
  const data = state?.kind === 'done' ? state.data : null;
  const gate = valuationGate(state);
  const statements = data?.statements ?? [];
  const latest = statements.at(-1);
  const before = yearEarlier(statements);
  const columns = financialColumns(statements);
  const unit = data === null ? null : FINANCIAL_UNIT[data.currency];
  const revenueChange = latest === undefined ? null : financialChange(latest, before, 'revenue', false);

  return (
    <Card
      title="재무"
      meta={<span className="stocks-sub">최근 4분기 합 · 공시 기준{unit === null ? '' : ` · ${unit.label}`}</span>}
      summary={revenueChange === null ? undefined : `매출 전년 대비 ${financialChangeText(revenueChange, false)}`}
    >
      {gate ?? (data !== null && latest !== undefined && (
        <>
          <div className="stocks-table-wrap">
            <table className="stocks-table stocks-financials-table" aria-label={`재무 (${unit?.label})`}>
              <thead>
                <tr>
                  <th scope="col">항목</th>
                  {columns.map((c) => <th key={c.statement.end} scope="col" title={`${c.statement.end}까지 4분기 · ${c.statement.filed} 공시`}>{c.label}</th>)}
                  <th scope="col">전년 대비</th>
                </tr>
              </thead>
              <tbody>
                {FINANCIAL_ROWS.map(({ id, label, ratio }) => {
                  const change = financialChange(latest, before, id, ratio);
                  return (
                    <tr key={id}>
                      <th scope="row">{label}</th>
                      {columns.map((c) => (
                        <td key={c.statement.end}>{financialCell(financialValue(c.statement, id), ratio, data.currency)}</td>
                      ))}
                      <td className={`stock-${toneOf(change)}`}>{financialChangeText(change, ratio)}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          <p className="stocks-source-note">
            {VALUATION_SOURCE_NOTE[data.source]} · 연도 칸은 그해 마지막 분기까지 4분기 합(12월 결산이면 그해 실적), 분기 칸은 그 분기까지
            4분기 합 · 순이익과 자본은 지배주주 몫, ROE = 4분기 순이익 ÷ 분기 말 자본 · 전년 대비는 1년 전 같은 분기와 비교
          </p>
        </>
      ))}
    </Card>
  );
}
