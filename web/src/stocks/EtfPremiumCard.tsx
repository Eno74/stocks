// 괴리율 (ETF): a domestic ETF's market price against its NAV per share, read from KIS when the page
// opens and on every tick. Shown only; nothing orders on it.
import { useEffect, useState } from 'react';
import { formatChangeRate, formatFixed, MISSING } from '../lib/format.ts';
import { Card, CardState } from '../ui/Card.tsx';
import { getEtfPremium } from './api.ts';
import type { EtfPremiumAnswer } from './model.ts';
import { formatPrice } from './stocks.ts';
import { seoulTime } from './tradingReport.ts';

export type EtfPremiumState =
  | { symbol: string; kind: 'done'; data: EtfPremiumAnswer }
  | { symbol: string; kind: 'failed'; message: string };

/** The premium answer of symbol (null: none to read), read again on every tick; null while it loads. */
export function useEtfPremium(symbol: string | null, tick: number | null): EtfPremiumState | null {
  const [state, setState] = useState<EtfPremiumState | null>(null);
  useEffect(() => {
    void tick;
    if (symbol === null) return;
    let current = true;
    getEtfPremium(symbol).then(
      (data) => { if (current) setState({ symbol, kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ symbol, kind: 'failed', message: err instanceof Error ? err.message : '괴리율을 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [symbol, tick]);
  return symbol !== null && state?.symbol === symbol ? state : null;
}

/** Whether the answer is a card: an ETF's premium, or a failure to read it. */
export function hasEtfCard(state: EtfPremiumState | null): state is EtfPremiumState {
  return state !== null && (state.kind === 'failed' || state.data.premium !== null);
}

const SOURCE_NOTE =
  '괴리율 = 시장가 ÷ 1좌당 순자산가치(NAV) − 1 · 장중에는 거래소가 장 중에 내는 추정 NAV(iNAV), 장 밖에서는 한국투자증권의 최근 NAV · ' +
  '해외 자산 ETF는 기초시장이 닫힌 동안 iNAV를 선물·환율로 추정하므로 괴리가 커질 수 있음 · 추적오차율은 한국투자증권 값 · ' +
  '보기만 하고 자동투자 판단에는 쓰지 않음';

/** ETF 괴리율: the price against the NAV, the previous day's final NAV and the tracking error of a domestic ETF. */
export function EtfPremiumCard({ state }: { state: EtfPremiumState }) {
  const p = state.kind === 'done' ? state.data.premium : null;
  return (
    <Card
      title="ETF 괴리율"
      meta={p === null ? undefined : <span className="stocks-sub">{seoulTime(p.at)} · 한국투자증권</span>}
      summary={p === null ? undefined : formatChangeRate(p.premium)}
    >
      {state.kind === 'failed' ? (
        <CardState kind="error">괴리율을 가져오지 못함{state.message === '' ? '' : ` (${state.message})`}</CardState>
      ) : p !== null && (
        <>
          <dl className="stocks-stats is-three">
            <div><dt>시장가</dt><dd>{formatPrice(p.price, 'KRW')}</dd></div>
            <div><dt>{p.navKind === 'inav' ? 'iNAV(장중 추정)' : '최근 NAV'}</dt><dd>{formatPrice(p.nav, 'KRW')}</dd></div>
            <div><dt>괴리율</dt><dd>{formatChangeRate(p.premium)}</dd></div>
            <div><dt>전일 NAV</dt><dd>{p.prevNav === null ? MISSING : formatPrice(p.prevNav, 'KRW')}</dd></div>
            <div><dt>추적오차율</dt><dd>{p.trackingError === null ? MISSING : `${formatFixed(p.trackingError, 2)}%`}</dd></div>
          </dl>
          <p className="stocks-source-note">{SOURCE_NOTE}</p>
        </>
      )}
    </Card>
  );
}
