import { useEffect, useState } from 'react';
import { getMarketSentiment } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import type { MarketSentiment, SentimentIndicator, SentimentIndicatorId } from '../lib/model.ts';
import {
  dailyChange,
  formatDelta,
  formatPercentChange,
  formatSentimentDate,
  monthlyChange,
  SENTIMENT_LABEL,
  SENTIMENT_NUMBER,
  sourceNote,
  statusOf,
} from '../lib/sentiment.ts';
import { useCached } from '../lib/useCached.ts';
import { Card, CardState } from '../widgets/Card.tsx';

type State = { kind: 'done'; data: MarketSentiment } | { kind: 'failed'; message: string };

const KR: readonly SentimentIndicatorId[] = ['putCallVolume', 'putCallOpenInterest', 'vkospi', 'atmIv'];
const SEMIS: readonly SentimentIndicatorId[] = ['dram', 'flash'];

function Row({ label, indicator, data, monthly = false }: {
  label: string;
  indicator: SentimentIndicator | undefined;
  data: MarketSentiment;
  monthly?: boolean;
}) {
  const point = indicator?.history[indicator.history.length - 1] ?? null;
  const note = indicator === undefined ? null : sourceNote(statusOf(data, indicator.source));
  const history = indicator?.history ?? [];
  return (
    <li>
      <span className="stocks-economy-name">{label}</span>
      <span className="stocks-economy-value">
        {point === null ? (
          <span className="stocks-sub">{note ?? '자료 없음'}</span>
        ) : (
          <>
            <strong>{SENTIMENT_NUMBER.format(point.value)}</strong>
            <span className="stocks-sub">
              {monthly
                ? `전월 ${formatPercentChange(monthlyChange(history, 1))} · 전년 ${formatPercentChange(monthlyChange(history, 12))}`
                : `전일 ${formatDelta(dailyChange(history))}`}
              {` · ${formatSentimentDate(point.date, monthly)}`}
              {note !== null && ` · ${note}`}
            </span>
          </>
        )}
      </span>
    </li>
  );
}

/**
 * 보조 심리 지표 (#24): KOSPI200 put/call ratios and implied volatility, US volatility indices and memory
 * producer prices. Context only: the grades do not use them. Read once and on every market refresh tick;
 * the server collects once a day.
 */
export function SentimentCard() {
  const [state, setState] = useState<State | null>(null);
  const tick = useCached(caches.stocksIndices).fetchedAt;

  useEffect(() => {
    void tick;
    let current = true;
    getMarketSentiment().then(
      (data) => { if (current) setState({ kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ kind: 'failed', message: err instanceof Error ? err.message : '보조 지표를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [tick]);

  const data = state?.kind === 'done' ? state.data : null;
  const byId = (id: SentimentIndicatorId) => data?.indicators.find((ind) => ind.id === id);
  const stocks = data?.indicators.filter((ind) => ind.id === 'stockIv') ?? [];

  return (
    <Card title="보조 심리 지표" className="stocks-sentiment" meta={<span className="stocks-sub">참고용 · 등급에 쓰지 않음</span>}>
      {state === null ? (
        <CardState kind="loading">불러오는 중입니다…</CardState>
      ) : state.kind === 'failed' ? (
        <CardState kind="error">{state.message}</CardState>
      ) : data !== null && (
        <>
          <h3 className="stocks-sentiment-group">국내 · 코스피200 옵션</h3>
          <ul className="stocks-economy-list">
            {KR.map((id) => <Row key={id} label={SENTIMENT_LABEL[id]} indicator={byId(id)} data={data} />)}
          </ul>
          <h3 className="stocks-sentiment-group">미국 · 변동성 지수</h3>
          <ul className="stocks-economy-list">
            <Row label={SENTIMENT_LABEL.vxn} indicator={byId('vxn')} data={data} />
            {stocks.map((ind) => <Row key={ind.series + (ind.symbol ?? '')} label={`${ind.symbol ?? ''} 변동성`} indicator={ind} data={data} />)}
          </ul>
          <p className="card-note">미국 풋/콜 비율은 무료로 쓸 수 있는 출처가 없어 보이지 않습니다.</p>
          <h3 className="stocks-sentiment-group">반도체 가격 · 생산자물가지수 (2020=100)</h3>
          <ul className="stocks-economy-list">
            {SEMIS.map((id) => <Row key={id} label={SENTIMENT_LABEL[id]} indicator={byId(id)} data={data} monthly />)}
          </ul>
        </>
      )}
      <p className="stocks-source-note">
        풋/콜·VKOSPI: 금융위원회 파생상품시세정보·지수시세정보(한국거래소, 공공누리 제4유형) · ATM 내재변동성: 한국투자증권 ·
        VXN·종목 변동성: Cboe, FRED · 반도체: 한국은행 ECOS 생산자물가지수. This product uses the FRED® API but is not
        endorsed or certified by the Federal Reserve Bank of St. Louis.
      </p>
    </Card>
  );
}
