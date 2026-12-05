import { useEffect, useState } from 'react';
import { getStockConsensus } from './api.ts';
import { changeText, epsChange, OPINION_LABELS, targetGap } from './consensus.ts';
import type { StockConsensus, StockCurrency } from './model.ts';
import { formatPrice, formatRate, toneOf } from './stocks.ts';
import { Card, CardState } from '../ui/Card.tsx';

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
    <Card
      title="증권사 리포트"
      meta={latest === null ? undefined : (
        <span className="stocks-sub">{shortDate(latest.date)} 기준{covered > 0 ? ` · ${covered}개 증권사` : ''}</span>
      )}
      summary={latest?.targetPrice == null || own?.kind !== 'done' ? undefined : `목표가 ${formatPrice(latest.targetPrice, own.data.currency)}`}
    >
      {own === null ? (
        <CardState kind="loading">불러오는 중입니다…</CardState>
      ) : own.kind === 'failed' ? (
        <CardState kind="error">{own.message}</CardState>
      ) : !own.data.configured ? (
        <p className="card-note">투자의견·목표주가·EPS 추정치를 주는 증권사 연동이 없습니다. 서버에 한국투자증권 Open API 키가 있어야 모읍니다.</p>
      ) : !own.data.covered ? (
        <CardState kind="empty">한국투자증권 Open API는 국내 상장 종목의 투자의견·목표주가·추정실적만 주므로 이 종목은 다루지 않습니다.</CardState>
      ) : latest === null ? (
        <p className="card-note">아직 모은 자료가 없습니다. 관심 종목의 투자의견·목표주가·EPS 추정치를 매일 오전 8시에 모읍니다.</p>
      ) : latest.brokers.length === 0 && latest.eps12m === null ? (
        <CardState kind="empty">최근 6개월 동안 나온 증권사 리포트와 한국투자증권 추정실적이 없는 종목입니다.</CardState>
      ) : (
        <ConsensusBody data={own.data} price={price} currency={currency} />
      )}
    </Card>
  );
}

function ConsensusBody({ data, price, currency }: { data: StockConsensus; price: number | null; currency: StockCurrency }) {
  const latest = data.latest;
  if (latest === null) return null;
  const gap = targetGap(latest.targetPrice, price);
  const month = epsChange(data.epsHistory, 30);
  const quarter = epsChange(data.epsHistory, 90);
  const money = (value: number | null) => (value === null ? '—' : formatPrice(value, currency));
  const dates = latest.brokers.flatMap((b) => (b.targetPrice !== null && b.reportDate !== null ? [b.reportDate] : [])).sort();
  return (
    <>
      <dl className="stocks-stats is-three">
        <div title="증권사마다 최신 리포트의 목표주가 평균">
          <dt>평균 목표주가</dt><dd>{money(latest.targetPrice)}</dd>
        </div>
        <div title="평균 목표주가 ÷ 현재가 − 1"><dt>괴리율</dt><dd className={`stock-${toneOf(gap)}`}>{formatRate(gap)}</dd></div>
        <div><dt>투자의견</dt><dd>{latest.opinion === null ? '—' : OPINION_LABELS[latest.opinion]}</dd></div>
      </dl>
      {dates.length > 0 && (
        <p className="card-note">{shortDate(dates[0] ?? '')} ~ {shortDate(dates.at(-1) ?? '')} 리포트 {dates.length}개 평균 (최근 90일, 증권사마다 최신 리포트)</p>
      )}
      {latest.eps12m === null ? (
        <p className="card-note">12개월 EPS 추정치는 한국투자증권 리서치가 실적을 추정하는 종목(약 160개)에만 있습니다.</p>
      ) : (
        <dl className="stocks-stats is-three">
          <div><dt>12개월 EPS 추정치</dt><dd>{money(latest.eps12m)}</dd></div>
          <div><dt>1개월 변화</dt><dd className={`stock-${toneOf(month)}`}>{formatRate(month)}</dd></div>
          <div><dt>3개월 변화</dt><dd className={`stock-${toneOf(quarter)}`}>{formatRate(quarter)}</dd></div>
        </dl>
      )}
      {data.changes.length === 0 ? (
        <CardState kind="empty">모으기 시작한 뒤 최근 3개월 동안 바뀐 투자의견·목표주가·EPS 추정치가 없습니다.</CardState>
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
