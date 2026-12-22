import { type FormEvent, Fragment, useEffect, useId, useState } from 'react';
import { ServerError } from '../lib/api.ts';
import { formatFixed, formatKrw, formatLargeAmount, formatSigned, MISSING } from '../lib/format.ts';
import { useEntryState } from '../lib/historyEntry.ts';
import type { TradingUniverse, TradingUniverseWeek } from '../lib/model.ts';
import { getTradingUniverse, POOL_WHY_LABEL, setUniverseOverride } from '../lib/trading.ts';
import { Card, CardState } from '../ui/Card.tsx';
import { Chevron } from '../ui/Chevron.tsx';
import { StockLink } from './StockLink.tsx';
import { symbolText, useStockNames } from './stockNames.ts';
import { seoulTime } from './tradingReport.ts';

type Read = { kind: 'loading' } | { kind: 'error'; message: string } | { kind: 'ready'; universe: TradingUniverse | null };

const ACTION_LABEL = { include: '포함', exclude: '제외', clear: '해제' } as const;

/** The week's state in words: when its pick took effect, or until when the reviewer may judge it. */
function weekState(week: TradingUniverseWeek): string {
  if (week.closedAt !== null) return `${seoulTime(week.closedAt)}부터 적용`;
  if (week.reviewDue !== null) return `평가 중 · ${seoulTime(week.reviewDue)} 마감`;
  return '적용 전';
}

/**
 * The stocks sleeve's candidates the rule picks each week (docs/trading.md 9 '종목 자동 선정'): the
 * newest week's ranking with the reviewer's verdicts, and the owner's overrides, which the engine
 * follows within ten minutes without a restart. An override needs a reason; every change is audited.
 */
export function UniverseCard() {
  const [read, setRead] = useState<Read>({ kind: 'loading' });
  const [symbol, setSymbol] = useState('');
  const [action, setAction] = useState<keyof typeof ACTION_LABEL>('include');
  const [reason, setReason] = useState('');
  const [sending, setSending] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);
  // The candidates whose review reason is unfolded under their row.
  const [unfolded, setUnfolded] = useEntryState<readonly string[]>('universe', []);
  const reasonId = useId();
  const fold = (sym: string) => setUnfolded(unfolded.includes(sym) ? unfolded.filter((s) => s !== sym) : [...unfolded, sym]);
  useEffect(() => {
    let current = true;
    getTradingUniverse().then(
      (universe) => { if (current) setRead({ kind: 'ready', universe }); },
      (err: unknown) => {
        if (current) setRead({ kind: 'error', message: err instanceof Error ? err.message : '종목 선정을 읽지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, []);
  const shown = read.kind === 'ready' && read.universe !== null ? read.universe : null;
  const names = useStockNames([...(shown?.latest?.picks ?? []).map((p) => p.symbol), ...(shown?.overrides ?? []).map((o) => o.symbol)]);

  const send = async (sym: string, act: keyof typeof ACTION_LABEL) => {
    setSending(true);
    setFailure(null);
    try {
      const universe = await setUniverseOverride(sym.trim().toUpperCase(), act, reason.trim());
      setRead({ kind: 'ready', universe });
      setSymbol('');
      setReason('');
    } catch (err) {
      const server = err instanceof ServerError && err.reason !== null ? ` 서버: ${err.reason}` : '';
      setFailure(`${err instanceof Error ? err.message : '바꾸지 못했습니다.'}${server}`);
    } finally {
      setSending(false);
    }
  };
  const submit = (event: FormEvent) => {
    event.preventDefault();
    void send(symbol, action);
  };

  if (read.kind !== 'ready' || read.universe === null) {
    return (
      <Card title="종목 판단 후보">
        {read.kind === 'loading' ? (
          <CardState kind="loading">종목 선정을 읽는 중입니다…</CardState>
        ) : read.kind === 'error' ? (
          <CardState kind="error">{read.message}</CardState>
        ) : (
          <CardState kind="empty">이 서버에는 규칙으로 후보를 고르는 종목 판단 묶음이 없습니다.</CardState>
        )}
      </Card>
    );
  }
  const u = read.universe;
  const week = u.latest;
  const overrides = new Map(u.overrides.map((o) => [o.symbol, o]));
  const meta = [`1주 ${formatKrw(u.rule.maxPrice)} 이하`, `거래대금 ${formatLargeAmount(u.rule.minTurnover, 'KRW')} 이상`,
    `등급 ${formatSigned(u.minGrade, 0)} 이상`, `악재 공시 ${u.vetoDays}일`, `상위 ${u.rule.size}개`,
    u.reviewer ? '평가자 있음' : '평가자 없음'].join(' · ');
  return (
    <Card title="종목 판단 후보" meta={meta}>
      {week === null ? (
        <CardState kind="empty">아직 선정한 주가 없습니다. 거래일이 시작되면(서울 07:00) 그 주의 후보를 고릅니다.</CardState>
      ) : (
        <>
          <p className="stocks-sub">
            {week.week} 주 · {weekState(week)}
            {u.effective !== null && u.effective.week !== week.week && ` · 지금 엔진은 ${u.effective.week} 주의 후보를 씁니다`}
          </p>
          <div className="stocks-table-wrap">
            <table className="stocks-table trading-table">
              <thead>
                <tr>
                  <th scope="col">순위</th>
                  <th scope="col" className="is-left">종목</th>
                  <th scope="col">등급</th>
                  <th scope="col">점수</th>
                  <th scope="col">1주</th>
                  <th scope="col">거래대금(20일 평균)</th>
                  <th scope="col" className="is-left">규칙</th>
                  <th scope="col" className="is-left">평가</th>
                </tr>
              </thead>
              <tbody>
                {week.picks.map((p) => {
                  const review = week.reviews[p.symbol];
                  const override = overrides.get(p.symbol);
                  const open = unfolded.includes(p.symbol);
                  const rowId = `${reasonId}-${p.symbol}`;
                  return (
                    <Fragment key={p.symbol}>
                    <tr className={p.picked ? 'is-picked' : undefined}>
                      <td>{p.rank}</td>
                      <th scope="row" className="is-left">
                        <StockLink symbol={p.symbol} names={names} />
                        {override !== undefined && <small className="trading-tag"> 직접 {ACTION_LABEL[override.action]}</small>}
                      </th>
                      <td>{formatSigned(p.grade, 0)}</td>
                      <td>{formatFixed(p.score * 100, 0)}</td>
                      <td>{p.priceKrw > 0 ? formatKrw(p.priceKrw) : MISSING}</td>
                      <td>{p.turnoverKrw > 0 ? formatLargeAmount(p.turnoverKrw, 'KRW') : MISSING}</td>
                      <td className="is-left">{POOL_WHY_LABEL[p.why ?? '']}</td>
                      <td className="is-left">
                        {review === undefined ? (p.picked && u.reviewer ? '평가 없음' : '') : (
                          <>
                            <strong>{review.verdict === 'hold' ? '보류' : '통과'}</strong>
                            <button type="button" className="trading-reason-toggle" aria-expanded={open} aria-controls={rowId}
                              aria-label={`${symbolText(p.symbol, names)} 평가 이유`}
                              onClick={() => fold(p.symbol)}>
                              <Chevron />
                            </button>
                          </>
                        )}
                      </td>
                    </tr>
                    {review !== undefined && (
                      <tr id={rowId} className="trading-reason-row" hidden={!open}>
                        <td colSpan={8} className="is-left trading-reason">{review.reason}</td>
                      </tr>
                    )}
                    </Fragment>
                  );
                })}
              </tbody>
            </table>
          </div>
        </>
      )}
      {u.overrides.length > 0 && (
        <ul className="trading-overrides">
          {u.overrides.map((o) => (
            <li key={o.symbol}>
              <strong><StockLink symbol={o.symbol} names={names} /></strong> 직접 {ACTION_LABEL[o.action]} · {o.reason} · {seoulTime(o.changedAt)}
              {week?.reviews[o.symbol] !== undefined && ` · 평가 ${week.reviews[o.symbol]?.verdict === 'hold' ? '보류' : '통과'}`}
            </li>
          ))}
        </ul>
      )}
      <form className="trading-override-form" onSubmit={submit}>
        <label>
          <span>종목</span>
          <input type="text" value={symbol} maxLength={12} required onChange={(event) => setSymbol(event.target.value)} />
        </label>
        <label>
          <span>덮어쓰기</span>
          <select value={action} onChange={(event) => setAction(event.target.value as keyof typeof ACTION_LABEL)}>
            <option value="include">늘 후보로 포함</option>
            <option value="exclude">후보에서 제외(들고 있으면 판다)</option>
            <option value="clear">덮어쓰기 해제(규칙대로)</option>
          </select>
        </label>
        <label>
          <span>사유</span>
          <input type="text" value={reason} maxLength={200} required onChange={(event) => setReason(event.target.value)} />
        </label>
        <button type="submit" className="pill" disabled={sending || symbol.trim() === '' || reason.trim() === ''}>적용</button>
      </form>
      {failure !== null && <p className="trading-failure" role="alert">{failure}</p>}
      <p className="stocks-sub trading-foot">
        매주 수집하는 종목(관심 종목과 등급 비교군) 중 조건을 채운 상위 종목이 후보가 되고, 종목 판단 묶음은 그 안에서 월말 등급으로 삽니다.
        평가의 화살표를 누르면 그 줄 밑에 평가자의 이유가 펼쳐집니다.
        들고 있는 종목은 규칙에서 빠져도 후보로 남고, 직접 제외한 종목만 팝니다. 평가자의 보류는 그 주 후보에서 빼기만 하며, 직접 포함한 종목은
        보류돼도 남습니다. 덮어쓰기는 재시작 없이 10분 안에 엔진에 반영되고 변경 기록이 남습니다.
      </p>
    </Card>
  );
}
