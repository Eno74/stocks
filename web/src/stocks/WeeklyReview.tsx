import { useEffect, useState } from 'react';
import { Grid } from '../layout/Grid.tsx';
import { formatFixed, formatKrw, MISSING } from '../lib/format.ts';
import { Card, CardState } from '../ui/Card.tsx';
import { getWeeklyReviews } from './api.ts';
import type { WeeklyAB, WeeklyReview, WeeklyReviews, WeeklyTrading } from './model.ts';
import { toneOf } from './stocks.ts';
import { comparisonVerdict } from './tradingReport.ts';
import {
  AI_STATUS_TEXT,
  benchmarkGap,
  countsText,
  scheduleItems,
  weekdayDate,
  weeklyPrice,
  weeklyRate,
  weeklyShare,
  weekRange,
} from './weeklyReview.ts';

type State = { kind: 'done'; data: WeeklyReviews } | { kind: 'failed'; message: string };

/** A rate colored by direction. */
function Rate({ value }: { value: number | null }) {
  return <span className={`stock-${toneOf(value)}`}>{weeklyRate(value)}</span>;
}

/**
 * 주간 회고 tab: the reviews the server made on Sundays (the same as the Discord trading channel got),
 * the list of past weeks beside the one read. Every number is the server's; the AI sentences are labelled.
 */
export function WeeklyReviewScreen() {
  const [state, setState] = useState<State | null>(null);
  const [picked, setPicked] = useState<string | null>(null);
  useEffect(() => {
    let current = true;
    getWeeklyReviews().then(
      (data) => { if (current) setState({ kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ kind: 'failed', message: err instanceof Error ? err.message : '주간 회고를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, []);
  const data = state?.kind === 'done' ? state.data : null;
  const shown = data === null ? null : data.items.find((item) => item.week === picked) ?? data.items[0] ?? null;

  const list = (
    <Card title="지난 회고" className="weekly-list-card" meta={data === null ? undefined : <span className="stocks-sub">{settingText(data)}</span>}>
      {state === null ? (
        <CardState kind="loading">주간 회고를 불러오는 중입니다…</CardState>
      ) : state.kind === 'failed' ? (
        <CardState kind="error">{state.message}</CardState>
      ) : state.data.items.length === 0 ? (
        <CardState kind="empty">아직 회고가 없습니다. 일요일 저녁에 지난 한 주를 모아 첫 회고를 만듭니다.</CardState>
      ) : (
        <ol className="weekly-list" aria-label="지난 주간 회고">
          {state.data.items.map((item) => (
            <li key={item.week}>
              <button type="button" className="weekly-pick" aria-pressed={item.week === shown?.week} onClick={() => setPicked(item.week)}>
                <span className="weekly-pick-week">{weekRange(item.week, item.to)}</span>
                <Rate value={item.trading?.account.return ?? null} />
                <span className="stocks-sub">{pickNote(item)}</span>
              </button>
            </li>
          ))}
        </ol>
      )}
      {data !== null && (
        <p className="stocks-source-note">
          이번 달 AI 비용 {formatKrw(Math.round(data.monthCostKrw * 10) / 10)} / 예산 {formatKrw(data.budgetKrw)} · 넘으면 숫자만 보냅니다
        </p>
      )}
    </Card>
  );
  const review = shown === null ? null : <ReviewCard review={shown} />;
  return <Grid rows={[[{ size: 'S', cards: { list } }, { size: 'L', cards: { review } }]]} />;
}

/** The server's setting: "일요일 20:00 · 디스코드 거래 채널", or why it makes none. */
function settingText(data: WeeklyReviews): string {
  if (!data.on || data.time === null) return '이 서버는 회고를 만들지 않습니다';
  return `일요일 ${data.time} · ${data.discord ? '디스코드 거래 채널' : '웹에만'}`;
}

function pickNote(item: WeeklyReview): string {
  const notes: string[] = [];
  if (item.late) notes.push('늦게');
  if (item.ai.lines.length === 0) notes.push('숫자만');
  return notes.join(' · ');
}

function ReviewCard({ review }: { review: WeeklyReview }) {
  const sent = review.sentAt === null ? '디스코드에 보내지 않음' : '디스코드에 보냄';
  return (
    <Card
      title={`주간 회고 ${weekRange(review.week, review.to)}`}
      className="weekly-review"
      meta={<span className="stocks-sub">{review.late ? `서버가 꺼져 있어 늦게 만듦 · ${sent}` : sent}</span>}
    >
      <section className="weekly-section" aria-label="페이퍼 결과">
        <h3 className="weekly-section-title">페이퍼 결과</h3>
        {review.trading === null ? (
          <CardState kind="error">자동투자 원장을 읽지 못했습니다.</CardState>
        ) : (
          <TradingWeek trading={review.trading} />
        )}
      </section>
      {review.trading !== null && review.trading.ab !== null && <BooksWeek ab={review.trading.ab} />}
      {review.trading !== null && (
        <section className="weekly-section" aria-label="주문·보류·거절·자동 정지">
          <h3 className="weekly-section-title">주문·보류·거절·자동 정지</h3>
          <dl className="weekly-counts">
            {([['주문', review.trading.orders], ['호가 보류', review.trading.held], ['거절', review.trading.rejected],
              ['자동 정지', review.trading.halts]] as const).map(([label, counts]) => (
              <div key={label}>
                <dt>{label}</dt>
                <dd>{countsText(counts)}</dd>
              </div>
            ))}
          </dl>
        </section>
      )}
      <Theses review={review} />
      <Schedule review={review} />
      <section className="weekly-section weekly-ai" aria-label="AI 해석">
        <h3 className="weekly-section-title">AI 해석</h3>
        {review.ai.lines.length === 0 ? (
          <p className="card-note">{AI_STATUS_TEXT[review.ai.status]}</p>
        ) : (
          <ul className="weekly-ai-lines">
            {review.ai.lines.map((line) => <li key={line}>{line}</li>)}
          </ul>
        )}
        <p className="stocks-source-note">
          DeepSeek{review.ai.model === null ? '' : `(${review.ai.model})`}이 위 집계(비율·건수)만 보고 쓴 문장입니다. 숫자는 서버가 계산했고, 자동투자
          판단에는 쓰지 않습니다 · 투자 권유가 아닙니다
        </p>
      </section>
    </Card>
  );
}

function TradingWeek({ trading }: { trading: WeeklyTrading }) {
  return (
    <>
      {!trading.running && <p className="card-note">이 서버에서 자동투자 엔진이 돌지 않아 원장의 기록만 모았습니다.</p>}
      <dl className="stocks-stats">
        <div>
          <dt>계좌 주간 수익</dt>
          <dd><Rate value={trading.account.return} /></dd>
        </div>
        <div>
          <dt>주간 최대 낙폭</dt>
          <dd>{weeklyShare(trading.account.drawdown, 2)}</dd>
        </div>
        <div>
          <dt>S&amp;P 500 단순 보유</dt>
          <dd><Rate value={trading.benchmark} /> <span className="stocks-sub">{benchmarkGap(trading)}</span></dd>
        </div>
        <div>
          <dt>S&amp;P 500 합산 노출</dt>
          <dd>{weeklyShare(trading.sp500)}</dd>
        </div>
      </dl>
      {trading.sleeves.length > 0 && (
        <div className="stocks-table-wrap">
          <table className="stocks-table weekly-table">
            <thead>
              <tr>
                <th scope="col">묶음</th>
                <th scope="col">주간 수익</th>
                <th scope="col">최대 낙폭</th>
              </tr>
            </thead>
            <tbody>
              {trading.sleeves.map((s) => (
                <tr key={s.id}>
                  <th scope="row">{s.id}</th>
                  <td><Rate value={s.return} /></td>
                  <td>{weeklyShare(s.drawdown, 2)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <p className="stocks-source-note">
        거래일 끝 스냅샷으로 잰 원화 기준입니다(자동투자 기록의 자산 곡선과 같은 계산). S&amp;P 500 단순 보유는 같은 주 정기 적립 묶음 ETF(기본 TIGER
        미국S&amp;P500)의 수정 종가 수익률, 옆은 계좌와의 차이입니다.
      </p>
    </>
  );
}

/** Paper book A against book B up to the end of the week. */
function BooksWeek({ ab }: { ab: WeeklyAB }) {
  const verdict = comparisonVerdict({ ...ab, verdict: ab });
  // A review made under the earlier bar kept no ratios.
  const ratio = (v: number) => (ab.decision === '' ? MISSING : formatFixed(v, 2));
  return (
    <section className="weekly-section" aria-label="장부 A·B 비교">
      <h3 className="weekly-section-title">장부 A·B 비교 <span className="stocks-sub">{ab.from} ~ {ab.to} · 거래일 {ab.days}일</span></h3>
      <div className="stocks-table-wrap">
        <table className="stocks-table weekly-table">
          <thead>
            <tr>
              <th scope="col">장부</th>
              <th scope="col">누적 수익</th>
              <th scope="col">연수익</th>
              <th scope="col">최대 낙폭</th>
              <th scope="col">변동성(연)</th>
              <th scope="col">샤프</th>
              <th scope="col">소르티노</th>
              <th scope="col">칼마</th>
              <th scope="col">회전율(연)</th>
            </tr>
          </thead>
          <tbody>
            {([['A · 현행 규칙', ab.a], ['B · 시험 설정', ab.b]] as const).map(([label, book]) => (
              <tr key={label}>
                <th scope="row">{label}</th>
                <td><Rate value={book.return} /></td>
                <td>{ab.enough ? <Rate value={book.cagr} /> : <span className="stocks-sub">표본 부족</span>}</td>
                <td>{weeklyShare(book.maxDrawdown, 2)}</td>
                <td>{weeklyShare(book.volatility, 2)}</td>
                <td>{ratio(book.sharpe)}</td>
                <td>{ratio(book.sortino)}</td>
                <td>{ab.enough ? ratio(book.calmar) : <span className="stocks-sub">표본 부족</span>}</td>
                <td>{book.turnover.toFixed(2)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <p className="stocks-source-note">
        {verdict.warning !== null && <strong>{verdict.warning} </strong>}
        판정: <strong>{verdict.decision}</strong> {verdict.line}{verdict.warning === null ? '' : '(참고)'}
      </p>
    </section>
  );
}

function Theses({ review }: { review: WeeklyReview }) {
  const { theses } = review;
  return (
    <section className="weekly-section" aria-label="가설 성적표">
      <h3 className="weekly-section-title">가설 성적표</h3>
      <p>
        이번 주 판정 {theses.achieved + theses.missed}건: 맞음 {theses.achieved} · 빗나감 {theses.missed}
        {theses.canceled > 0 && ` · 취소 ${theses.canceled}`}
        {theses.hitRate !== null && (
          <span className="stocks-sub"> · 누적 {theses.judged}건 적중률 {weeklyShare(theses.hitRate)}</span>
        )}
      </p>
      {theses.misses.length > 0 && (
        <ul className="weekly-misses" aria-label="빗나간 가설">
          {theses.misses.map((m) => (
            <li key={`${m.symbol}-${m.deadline}-${m.target}`}>
              <strong>{m.name}</strong> {m.direction === 'up' ? '상승' : '하락'} 목표 {weeklyPrice(m.target, m.currency)}
              <span className="stocks-sub">
                {' '}· 시작 {weeklyPrice(m.start, m.currency)} · 기한 {weekdayDate(m.deadline)}
                {m.close !== null && ` · 판정 종가 ${weeklyPrice(m.close, m.currency)}`}
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function Schedule({ review }: { review: WeeklyReview }) {
  const items = scheduleItems(review.schedule);
  return (
    <section className="weekly-section" aria-label="다음 주 일정">
      <h3 className="weekly-section-title">다음 주 일정 <span className="stocks-sub">{weekRange(review.schedule.from, review.schedule.to)}</span></h3>
      {items.length === 0 ? (
        <p className="card-note">관심 종목 실적·큰 지표·휴장·만기·지수 변경·분배락이 없습니다.</p>
      ) : (
        <ul className="weekly-schedule">
          {items.map((it) => (
            <li key={`${it.kind}-${it.date}-${it.market}-${it.title}`}>
              <span className="weekly-schedule-when">{weekdayDate(it.date)}{it.time === null ? '' : ` ${it.time}`}</span>
              <span className={`weekly-kind is-${KIND_CLASS[it.kind]}`}>{it.kind}</span>
              <span>
                {it.title}
                {it.estimated && <span className="stocks-sub"> (추정)</span>}
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

const KIND_CLASS = { 휴장: 'closure', 지표: 'indicator', 실적: 'earnings', 만기: 'expiry', 지수: 'index', ETF: 'distribution' } as const;
