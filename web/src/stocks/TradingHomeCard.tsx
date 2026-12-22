// 자동매매 현황 on the home: what the engine is doing and will do next (each sleeve's latest decision
// and why it rests), read from the trading status the market strip already shares, today's order log
// and the paper books' comparison. Nothing here orders; the state opens the trading panel, the link the
// record's performance screen.
import { formatFixed, formatKrw, formatSigned, MISSING } from '../lib/format.ts';
import type { TradingStatus } from '../lib/model.ts';
import { tradingHash } from '../lib/route.ts';
import {
  ACTOR_LABEL,
  getTradingLog,
  getTradingPerformance,
  HALT_LABEL,
  modeLabel,
  openTradingPanel,
  reasonLabel,
  useTradingStatus,
} from '../lib/trading.ts';
import { Card, CardState } from '../ui/Card.tsx';
import { LinkedText, StockLink } from './StockLink.tsx';
import { useStockNames } from './stockNames.ts';
import { nextLines, outlookSymbols, sleeveRows } from './tradingOutlook.ts';
import { Rate, useRead, Won } from './TradingScreen.tsx';
import {
  comparisonVerdict,
  dayCounts,
  heldSymbols,
  intentOutcome,
  OUTCOME_LABEL,
  seoulTime,
  totalReturn,
} from './tradingReport.ts';

/** The newest orders and the largest holdings the card lists. */
const RECENT = 4;
const HELD = 5;

export function TradingHomeCard() {
  const { status, error } = useTradingStatus();
  return (
    <Card
      title="자동매매 현황"
      meta={<a className="card-meta-link" href={tradingHash('strategy')}>가짜 주문 성과 보기</a>}
      summary={status === null ? undefined : `${modeLabel(status)} · ${HALT_LABEL[status.halt]}`}
    >
      {status === null ? (
        error === null ? <CardState kind="loading">자동투자 상태를 읽는 중입니다…</CardState> : <CardState kind="error">{error}</CardState>
      ) : (
        <TradingHome status={status} />
      )}
    </Card>
  );
}

function TradingHome({ status }: { status: TradingStatus }) {
  const day = status.tradingDay;
  // Today's log again whenever the newest intent changes; the books once a trading day (closed days only).
  const log = useRead(`${day}/${status.recentIntents[0]?.updatedAt ?? ''}`, () => getTradingLog(day, day), '오늘 주문을 읽지 못했습니다.');
  const perf = useRead(day, getTradingPerformance, '장부 비교를 읽지 못했습니다.');
  const recent = status.recentIntents.slice(0, RECENT);
  const held = heldSymbols(status);
  const pending = outlookSymbols(status);
  const names = useStockNames([...recent.map((i) => i.symbol), ...held.slice(0, HELD).map((h) => h.symbol), ...pending]);
  const linked = (text: string) => <LinkedText text={text} symbols={pending} names={names} />;
  const next = nextLines(status, names);
  const rows = sleeveRows(status, names);
  const counts = log !== null && 'value' in log ? dayCounts(log.value.intents) : null;
  const total = totalReturn(status);
  const comparison = perf !== null && 'value' in perf ? perf.value.comparison : null;
  // Who stopped it, why and when, while it is not active.
  const why = status.halt === 'active' || status.changedBy === '' ? '' : [ACTOR_LABEL[status.changedBy], reasonLabel(status),
    status.changedAt === null ? '' : seoulTime(status.changedAt)].filter((s) => s !== '').join(' · ');

  if (!status.running && status.sleeves.length === 0) {
    return <CardState kind="empty">이 서버에서 자동투자가 꺼져 있고 원장에 체결이 없습니다.</CardState>;
  }
  return (
    <div className="auto-home">
      <p className="auto-state">
        <button type="button" className="strip-trading" aria-haspopup="dialog" title="자동투자 상태와 정지·재개"
          onClick={() => openTradingPanel(status.halt === 'active' ? null : 'resume')}>
          <span className={`trading-halt is-${status.halt}`}>{status.running ? HALT_LABEL[status.halt] : '엔진 꺼짐'}</span>
        </button>
        <span>{modeLabel(status)}</span>
        {why !== '' && (
          <span className="auto-reason">{why}</span>
        )}
      </p>

      {next !== null && status.outlook !== null && (
        <section className="auto-next" aria-label="다음 할 일">
          <p className="auto-next-line">
            <strong>다음 주문</strong>
            <span>
              {linked(next.a)}
              {next.b !== null && <small className="auto-trial">장부 B: {linked(next.b)}</small>}
            </span>
          </p>
          <ul className="auto-rests">
            {rows.map((row) => (
              <li key={row.id} className="auto-rest">
                <span className="auto-sleeve">{row.label}</span>
                <span>
                  {linked(row.line)}
                  {row.trial !== null && <small className="auto-trial">장부 B: {linked(row.trial)}</small>}
                </span>
              </li>
            ))}
          </ul>
          <p className="auto-next-note">
            엔진의 마지막 판단(<time dateTime={status.outlook.at}>{seoulTime(status.outlook.at)}</time>) 기준입니다.
          </p>
        </section>
      )}

      <dl className="stocks-stats auto-stats">
        <div>
          <dt>오늘 주문·체결</dt>
          <dd className="num">
            {counts === null ? `${status.account.ordersToday}건 · ${MISSING}` : `${counts.orders}건 · 체결 ${counts.fills}건`}
          </dd>
        </div>
        <div>
          <dt>총수익(분배금 포함)</dt>
          <dd>
            <Won value={total?.won ?? null} />
            <span className="stocks-stat-why">운용 자금 대비 <Rate value={total?.rate ?? null} /></span>
          </dd>
        </div>
      </dl>

      <div className="auto-split">
        <section>
          <h3 className="auto-head">최근 주문</h3>
          {recent.length === 0 ? (
            <p className="card-note">아직 주문이 없습니다.</p>
          ) : (
            <ol className="auto-list">
              {recent.map((intent) => {
                const outcome = intentOutcome(intent);
                return (
                  <li key={intent.id} className="auto-item">
                    <span className="auto-what">
                      <StockLink symbol={intent.symbol} names={names} market={intent.market} />
                      <small className="auto-when">
                        <time dateTime={intent.createdAt}>{seoulTime(intent.createdAt)}</time> · {intent.side === 'buy' ? '매수' : '매도'}{' '}
                        {formatFixed(intent.quantity, 0)}주
                      </small>
                    </span>
                    <span className={`trading-outcome auto-outcome is-${outcome}`}>{OUTCOME_LABEL[outcome]}</span>
                  </li>
                );
              })}
            </ol>
          )}
        </section>
  
        <section>
          <h3 className="auto-head">보유 {held.length}종목 · 평가 손익 <Won value={status.account.unrealized} /></h3>
          {held.length === 0 ? (
            <p className="card-note">보유 없음{status.account.cash === null ? '' : ` · 현금 ${formatKrw(status.account.cash)}`}</p>
          ) : (
            <ul className="auto-list">
              {held.slice(0, HELD).map((h) => (
                <li key={h.symbol} className="auto-item">
                  <span className="auto-what"><StockLink symbol={h.symbol} names={names} /></span>
                  <span className="auto-figure">
                    <Won value={h.unrealized} />{' '}
                    <Rate value={h.unrealized === null || h.cost <= 0 ? null : h.unrealized / h.cost} />
                  </span>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>

      <p className="auto-books">
        <strong>장부 A·B</strong>{' '}
        {perf === null
          ? '읽는 중'
          : 'error' in perf
            ? perf.error
            : comparison === null
              ? '장부 B가 없거나 함께 끝난 거래일이 아직 없습니다.'
              : `A ${formatSigned(comparison.a.return * 100, 2)}% · B ${formatSigned(comparison.b.return * 100, 2)}%${
                comparison.held === null ? '' : ` · S&P 500 보유 ${formatSigned(comparison.held.return * 100, 2)}%`} · 판정: ${
                comparisonVerdict(comparison).decision}`}
      </p>
      <p className="stocks-source-note">
        평가 손익은 엔진이 마지막으로 읽은 시세({status.quotesAt === null ? '없음' : seoulTime(status.quotesAt)}) 기준, 총수익은 실현
        손익과 세후 분배금을 더한 값입니다.
      </p>
    </div>
  );
}
