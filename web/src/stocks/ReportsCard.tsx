import { useEffect, useState } from 'react';
import { getStockConsensus } from '../lib/api.ts';
import { changeText, epsChange, OPINION_LABELS, targetGap } from '../lib/consensus.ts';
import type { StockConsensus, StockCurrency } from '../lib/model.ts';
import { formatPrice, formatRate, toneOf } from '../lib/stocks.ts';
import { PlannedNote } from './PlannedNote.tsx';

type State =
  | { symbol: string; kind: 'done'; data: StockConsensus }
  | { symbol: string; kind: 'failed'; message: string };

const ARROW = { up: '▲', down: '▼' } as const;

function shortDate(date: string): string {
  return `${Number(date.slice(5, 7))}/${Number(date.slice(8, 10))}`;
}

/**
 * 증권사 리포트 card: mean target price and its gap to the current price, the 12-month forward EPS
 * estimate and its change, and the recent opinion/target/EPS moves. The server collects once a day,
 * so the card loads once per symbol.
 */
export function ReportsCard({ symbol, price, currency }: { symbol: string; price: number | null; currency: StockCurrency }) {
  const [state, setState] = useState<State | null>(null);

  useEffect(() => {
    let current = true;
    getStockConsensus(symbol).then(
      (data) => { if (current) setState({ symbol, kind: 'done', data }); },
      (err: unknown) => {
        if (current) {
          setState({ symbol, kind: 'failed', message: err instanceof Error ? err.message : '리포트 자료를 가져오지 못했습니다.' });
        }
      },
    );
    return () => { current = false; };
  }, [symbol]);

  const own = state?.symbol === symbol ? state : null;
  const latest = own?.kind === 'done' ? own.data.latest : null;
  const covered = latest === null ? 0 : latest.brokers.filter((b) => b.targetPrice !== null).length;

  return (
    <section className="stocks-panel stocks-card stocks-o-reports" aria-labelledby="stocks-reports-h">
      <div className="stocks-card-head">
        <h2 id="stocks-reports-h">증권사 리포트</h2>
        {latest !== null && (
          <span className="stocks-sub stocks-card-hint">
            {shortDate(latest.date)} 기준{covered > 0 ? ` · ${covered}개 증권사` : ''}
          </span>
        )}
      </div>
      {own === null ? (
        <p className="stocks-note" role="status">불러오는 중입니다…</p>
      ) : own.kind === 'failed' ? (
        <p className="cache-error" role="alert">{own.message}</p>
      ) : latest === null ? (
        <p className="stocks-note">
          {own.data.configured
            ? '아직 모은 자료가 없습니다. 관심·보유 종목의 투자의견·목표주가·EPS 추정치를 매일 오전 8시에 모읍니다.'
            : '투자의견·목표주가·EPS 추정치를 주는 증권사 연동이 없습니다. 토스증권 Open API에는 이 자료가 없어 한국투자증권 연동 후 모읍니다.'}
        </p>
      ) : (
        <ConsensusBody data={own.data} price={price} currency={currency} />
      )}
      <PlannedNote what="AI 3줄 요약" />
    </section>
  );
}

function ConsensusBody({ data, price, currency }: { data: StockConsensus; price: number | null; currency: StockCurrency }) {
  const latest = data.latest;
  if (latest === null) return null;
  const gap = targetGap(latest.targetPrice, price);
  const month = epsChange(data.epsHistory, 30);
  const quarter = epsChange(data.epsHistory, 90);
  const money = (value: number | null) => (value === null ? '—' : formatPrice(value, currency));
  return (
    <>
      <dl className="stocks-stats is-three">
        <div><dt>평균 목표주가</dt><dd>{money(latest.targetPrice)}</dd></div>
        <div title="평균 목표주가 ÷ 현재가 − 1"><dt>괴리율</dt><dd className={`stock-${toneOf(gap)}`}>{formatRate(gap)}</dd></div>
        <div><dt>투자의견</dt><dd>{latest.opinion === null ? '—' : OPINION_LABELS[latest.opinion]}</dd></div>
      </dl>
      <dl className="stocks-stats is-three">
        <div><dt>12개월 EPS 추정치</dt><dd>{money(latest.eps12m)}</dd></div>
        <div><dt>1개월 변화</dt><dd className={`stock-${toneOf(month)}`}>{formatRate(month)}</dd></div>
        <div><dt>3개월 변화</dt><dd className={`stock-${toneOf(quarter)}`}>{formatRate(quarter)}</dd></div>
      </dl>
      {data.changes.length === 0 ? (
        <p className="stocks-note">최근 3개월 동안 바뀐 투자의견·목표주가·EPS 추정치가 없습니다.</p>
      ) : (
        <ul className="stocks-consensus-changes" aria-label="최근 변화">
          {data.changes.map((change) => (
            <li key={`${change.date}|${change.broker ?? ''}|${change.field}`}>
              <span className="stocks-sub">{shortDate(change.date)}</span>
              <span className={`stock-${change.direction}`}>{ARROW[change.direction]}</span>
              <span>{changeText(change, currency)}</span>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}
