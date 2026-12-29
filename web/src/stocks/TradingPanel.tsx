import { type FormEvent, useCallback, useEffect, useRef, useState } from 'react';
import { Drawer } from '../layout/Drawer.tsx';
import { stockLabel } from '../lib/format.ts';
import type {
  TradingBrokerOrder,
  TradingHandPart,
  TradingHandSymbol,
  TradingIntent,
  TradingRelease,
  TradingReleaseOrder,
  TradingStatus,
} from '../lib/model.ts';
import { HOME_HASH, TRADING_HASH } from '../lib/route.ts';
import { useStockNames } from './stockNames.ts';
import { priceText } from './tradingReport.ts';
import {
  ACTOR_LABEL,
  applyTradingState,
  bookHandSale,
  closeTradingPanel,
  dropStuckIntent,
  getHandSales,
  getReleaseOrders,
  HALT_LABEL,
  haltTrading,
  modeLabel,
  openTradingPanel,
  type PanelFocus,
  reasonLabel,
  refreshTradingStatus,
  releaseOrder,
  resumeTrading,
  sp500Label,
  type TradingFailure,
  tradingFailure,
  useTradingPanel,
  useTradingStatus,
} from '../lib/trading.ts';
import { Card } from '../ui/Card.tsx';

/** "12. 21. 14:03" in the browser's zone. */
function whenLabel(at: string | null): string {
  if (at === null) return '—';
  const d = new Date(at);
  return `${d.toLocaleDateString('ko-KR', { month: 'numeric', day: 'numeric' })} ${
    d.toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', hour12: false })}`;
}

/**
 * The trading panel, a drawer at the end edge while it is asked for (lib/trading.ts openTradingPanel):
 * the state the server saved and why, and the owner's halt and resume, each behind a reason and a
 * confirmation (a resume's reason is required: the server takes a resume only with both), and between
 * them the orders whose outcome is not known and the shares sold in the broker's app, which the owner
 * writes down the same way. A refused change shows the server's reason. The address TRADING_HASH (the Discord /상태 reply links it) opens it.
 */
export function TradingPanel() {
  const panel = useTradingPanel();
  useEffect(() => {
    const fromAddress = () => {
      if (location.hash !== TRADING_HASH) return;
      history.replaceState(history.state, '', location.pathname + location.search + HOME_HASH);
      openTradingPanel('resume');
    };
    fromAddress();
    addEventListener('hashchange', fromAddress);
    return () => removeEventListener('hashchange', fromAddress);
  }, []);
  if (!panel.open) return null;
  return (
    <Drawer label="자동투자" side="end" onClose={closeTradingPanel}>
      <TradingPanelBody focus={panel.focus} />
    </Drawer>
  );
}

/** Shows what a press just added, which may lie below what the panel has room for; a ref of it. */
const intoView = (element: HTMLElement | null) => element?.scrollIntoView({ block: 'nearest' });

type Step = { kind: 'form' } | { kind: 'confirm' } | { kind: 'sending' } | { kind: 'failed'; failure: TradingFailure };

function TradingPanelBody({ focus }: { focus: PanelFocus }) {
  const { status, error } = useTradingStatus();
  // The answer of the last change: its form is gone once the state moved (a halt shows the resume).
  const [notice, setNotice] = useState<{ text: string } | null>(null);
  const tell = useCallback((text: string) => setNotice({ text }), []);
  const told = useRef<HTMLParagraphElement>(null);
  // Above the forms, which may be scrolled past it. An answer equal to the last one shows itself again.
  useEffect(() => { if (notice !== null) intoView(told.current); }, [notice]);
  return (
    <Card title="자동투자" meta={status === null ? undefined : `거래일 ${status.tradingDay}`} className="trading-panel" bodyClassName="drawer-scroll">
      {status === null ? (
        <p className="trading-note">{error ?? '상태를 읽는 중입니다.'}</p>
      ) : (
        <>
          <TradingFacts status={status} />
          {error !== null && <p className="trading-note">마지막 읽기 실패: {error}</p>}
          {notice !== null && <p className="trading-done" role="status" ref={told}>{notice.text}</p>}
          {status.halt !== 'halted' && <ChangeForm action="halt" confirming={focus === 'halt' && notice === null} onDone={tell} />}
          {status.stuckIntents.length > 0 && <StuckOrders status={status} onDone={tell} />}
          {status.running && <HandSales key={status.reconciled ? 'agreed' : 'apart'} status={status} onDone={tell} />}
          {status.halt !== 'active' && <ChangeForm action="resume" blocked={resumeBlocked(status)} onDone={tell} />}
        </>
      )}
    </Card>
  );
}

function TradingFacts({ status }: { status: TradingStatus }) {
  const reason = reasonLabel(status);
  const names = useStockNames(status.sp500.parts.map((p) => p.symbol));
  const sp500 = sp500Label(status.sp500, names);
  return (
    <dl className="trading-facts">
      <dt>모드</dt>
      <dd>{modeLabel(status)}</dd>
      <dt>상태</dt>
      <dd><span className={`trading-halt is-${status.halt}`}>{HALT_LABEL[status.halt]}</span></dd>
      {reason !== '' && (
        <>
          <dt>이유</dt>
          <dd>{reason}</dd>
        </>
      )}
      {status.changedBy !== '' && (
        <>
          <dt>바꾼 때</dt>
          <dd>{whenLabel(status.changedAt)} · {ACTOR_LABEL[status.changedBy]}</dd>
        </>
      )}
      {status.running && (
        <>
          <dt>대사</dt>
          <dd>{status.reconciled ? '통과' : '기다리는 중'}</dd>
        </>
      )}
      <dt>마지막 시세</dt>
      <dd>{whenLabel(status.quotesAt)}</dd>
      <dt>오늘 주문</dt>
      <dd>{status.account.ordersToday}건</dd>
      {sp500 !== null && (
        <>
          <dt>S&amp;P 500 노출</dt>
          <dd>{sp500}</dd>
        </>
      )}
    </dl>
  );
}

/** What each change of the halt state says and sends. */
const CHANGES = {
  halt: {
    title: '정지',
    note: '새 주문을 멈추고, 진행 중인 주문은 다음 확인(1분 안)부터 취소를 요청합니다.',
    button: 'pill pill-danger',
    question: '지금 자동투자를 정지할까요?',
    reasonRequired: false,
    send: haltTrading,
    done: (changed: boolean) => (changed ? '정지했습니다.' : '이미 정지 상태입니다.'),
  },
  resume: {
    title: '재개',
    note: '정지 원인을 확인한 뒤 재개하세요. 재개는 사유를 적고 확인해야 되고, 디스코드에서는 할 수 없습니다.',
    button: 'pill',
    question: '재개하면 전략이 다시 주문합니다. 재개할까요?',
    reasonRequired: true,
    send: resumeTrading,
    done: (changed: boolean) => (changed ? '재개했습니다.' : '이미 정상 상태입니다.'),
  },
} as const;

function Failure({ failure }: { failure: TradingFailure }) {
  return (
    <div className="trading-failure" role="alert" ref={intoView}>
      <p>{failure.message}</p>
      {failure.reason !== null && <p className="trading-reason">서버: <code>{failure.reason}</code></p>}
    </div>
  );
}

/**
 * One change of the halt state: a reason (required for a resume), then a confirmation, then the server's answer.
 * `confirming` opens it at the confirmation (긴급 정지); `blocked` says why it cannot be sent now.
 */
function ChangeForm({ action, confirming = false, blocked = null, onDone }: {
  action: keyof typeof CHANGES;
  confirming?: boolean;
  blocked?: string | null;
  onDone(text: string): void;
}) {
  const change = CHANGES[action];
  const [step, setStep] = useState<Step>({ kind: confirming ? 'confirm' : 'form' });
  const [reason, setReason] = useState('');
  const asking = step.kind === 'confirm' || step.kind === 'sending';
  const confirm = (event: FormEvent) => {
    event.preventDefault();
    setStep({ kind: 'confirm' });
  };
  const send = async () => {
    setStep({ kind: 'sending' });
    try {
      const result = await change.send(reason.trim());
      setReason('');
      setStep({ kind: 'form' });
      onDone(change.done(result.changed));
      applyTradingState(result.state);
    } catch (err) {
      setStep({ kind: 'failed', failure: tradingFailure(err, action) });
    }
  };
  return (
    <section className="trading-action" aria-label={change.title}>
      <h3>{change.title}</h3>
      <p className="trading-note">{change.note}</p>
      {blocked !== null && <p className="trading-note">{blocked}</p>}
      <form onSubmit={confirm}>
        <label>
          <span>{change.reasonRequired ? '사유' : '사유(선택)'}</span>
          <input type="text" value={reason} maxLength={200} required={change.reasonRequired}
            disabled={step.kind === 'sending' || (change.reasonRequired && asking)}
            onChange={(event) => setReason(event.target.value)} />
        </label>
        {!asking && (
          <button type="submit" className={change.button} disabled={blocked !== null || (change.reasonRequired && reason.trim() === '')}>
            {change.title}…
          </button>
        )}
      </form>
      {asking && (
        <fieldset className="trading-confirm" ref={intoView}>
          <legend>{change.question}</legend>
          {change.reasonRequired && <p className="trading-note">사유: {reason.trim()}</p>}
          <div className="actions">
            <button type="button" className="pill pill-primary" disabled={step.kind === 'sending'} onClick={() => void send()}>
              {change.title} 확정
            </button>
            <button type="button" className="pill" disabled={step.kind === 'sending'} onClick={() => setStep({ kind: 'form' })}>취소</button>
          </div>
        </fieldset>
      )}
      {step.kind === 'failed' && <Failure failure={step.failure} />}
    </section>
  );
}

/** A number of the form with separators, unrounded: the confirmation shows what will be booked. */
function asWritten(value: string): string {
  return Number(value).toLocaleString('en-US', { maximumFractionDigits: 6 });
}

/** The orders whose outcome is not known, each with the form that releases it. */
function StuckOrders({ status, onDone }: { status: TradingStatus; onDone(text: string): void }) {
  const names = useStockNames(status.stuckIntents.map((i) => i.symbol));
  return (
    <section className="trading-action" aria-label="결과 모르는 주문">
      <h3>결과 모르는 주문</h3>
      <p className="trading-note">
        증권사의 답을 받지 못했거나 앱에서 정정해 이 종목의 주문을 막아 두었습니다. 증권사 앱의 주문 내역에서 이 주문을 찾아 나온 그대로 결과를 적으면 풀립니다.
        아직 서 있으면 앱에서 먼저 취소하세요.
      </p>
      <p className="trading-note">
        적은 내용이 증권사의 미체결 주문, 주문 내역, 보유 수량과 다르면 풀지 않습니다. 다만 증권사가 주문 내역에 보여 주지 않는 매수 체결은 서버도
        알아채지 못하니, '체결 없음'은 앱에서 확인하고 고르세요.
      </p>
      {status.stuckIntents.map((intent) => (
        <ReleaseForm key={intent.id} intent={intent} label={stockLabel(intent.symbol, names.get(intent.symbol))} usdKrw={status.usdKrw}
          blocked={status.running ? null : '이 서버에서 자동투자가 꺼져 있어 풀 수 없습니다.'} onDone={onDone} />
      ))}
    </section>
  );
}

/**
 * What became of one stuck order, as the owner read it in the broker's app: nothing filled, or the
 * shares, their average price and, for dollars, the rate to book them at (the latest one to begin with);
 * then a reason and a confirmation.
 */
function ReleaseForm({ intent, label, usdKrw, blocked, onDone }: {
  intent: TradingIntent;
  label: string;
  usdKrw: number | null;
  blocked: string | null;
  onDone(text: string): void;
}) {
  const [step, setStep] = useState<Step>({ kind: 'form' });
  const [result, setResult] = useState<'' | 'none' | 'filled'>('');
  const [shares, setShares] = useState('');
  const [price, setPrice] = useState('');
  const [rate, setRate] = useState(usdKrw === null ? '' : usdKrw.toFixed(2));
  const [reason, setReason] = useState('');
  const [own, setOwn] = useState<readonly string[]>([]);
  const dollars = intent.currency === 'USD';
  const asking = step.kind === 'confirm' || step.kind === 'sending';
  const order = `${label} ${intent.side === 'buy' ? '매수' : '매도'} ${intent.quantity}주`;
  const outcome: TradingRelease = result === 'filled'
    ? { filledQuantity: Number(shares), avgPrice: Number(price), ...(dollars ? { fx: Number(rate) } : {}) }
    : { filledQuantity: 0 };
  if (own.length > 0) outcome.ownOrders = [...own];
  const confirm = (event: FormEvent) => {
    event.preventDefault();
    setStep({ kind: 'confirm' });
  };
  const send = async () => {
    setStep({ kind: 'sending' });
    try {
      const { short } = await releaseOrder(intent.id, outcome, reason.trim());
      onDone(`${order}: 결과를 적고 풀었습니다. ${short
        ? '앱에서 직접 판 주식이 있어 보유가 아직 맞지 않습니다. 아래 \'앱에서 판 주식\'에 적어야 재개할 수 있습니다.'
        : '정지 상태는 그대로입니다.'}`);
      dropStuckIntent(intent.id);
    } catch (err) {
      setStep({ kind: 'failed', failure: tradingFailure(err, 'release') });
      void refreshTradingStatus();
    }
  };
  return (
    <div className="trading-stuck">
      <p>
        <strong>{order}</strong>
        <span className="trading-note">
          {intent.limitPrice === null ? '시장가' : `지정가 ${priceText(intent.limitPrice, intent.currency)}`} · {intent.sleeve} · {whenLabel(intent.createdAt)}
        </span>
      </p>
      {blocked !== null && <p className="trading-note">{blocked}</p>}
      <form onSubmit={confirm}>
        <label>
          <span>앱에서 확인한 결과</span>
          <select value={result} required disabled={asking} onChange={(event) => setResult(event.target.value as typeof result)}>
            <option value="">고르세요</option>
            <option value="none">체결 없음(접수 안 됨 또는 취소됨)</option>
            <option value="filled">체결됨(전부 또는 일부)</option>
          </select>
        </label>
        {result === 'filled' && (
          <>
            <label>
              <span>체결 수량(주)</span>
              <input type="number" value={shares} min={1} max={intent.quantity} step={1} required disabled={asking}
                onChange={(event) => setShares(event.target.value)} />
            </label>
            <label>
              <span>평균 체결가({dollars ? '달러' : '원'})</span>
              <input type="number" value={price} min={0} step="any" required disabled={asking}
                onChange={(event) => setPrice(event.target.value)} />
            </label>
            {dollars && (
              <label>
                <span>적용할 환율(원/달러)</span>
                <input type="number" value={rate} min={0} step="any" required disabled={asking}
                  onChange={(event) => setRate(event.target.value)} />
              </label>
            )}
          </>
        )}
        {blocked === null && <OwnOrders intent={intent} own={own} disabled={asking} onChange={setOwn} />}
        <label>
          <span>사유</span>
          <input type="text" value={reason} maxLength={200} required disabled={asking} onChange={(event) => setReason(event.target.value)} />
        </label>
        {!asking && (
          <button type="submit" className="pill" disabled={blocked !== null || result === '' || reason.trim() === ''}>풀기…</button>
        )}
      </form>
      {asking && (
        <fieldset className="trading-confirm" ref={intoView}>
          <legend>이 결과로 주문을 끝낼까요? 한 번 적으면 고칠 수 없습니다.</legend>
          <p className="trading-note">
            {result === 'filled'
              ? `${intent.quantity}주 중 ${outcome.filledQuantity}주 체결 · 평균 ${dollars
                ? `$${asWritten(price)} · 환율 ${asWritten(rate)}원` : `${asWritten(price)}원`}`
              : `${intent.quantity}주 중 체결 없음`}
          </p>
          {own.length > 0 && <p className="trading-note">직접 낸 주문이라고 고른 것: {own.length}건</p>}
          <p className="trading-note">사유: {reason.trim()}</p>
          <div className="actions">
            <button type="button" className="pill pill-primary" disabled={step.kind === 'sending'} onClick={() => void send()}>풀기 확정</button>
            <button type="button" className="pill" disabled={step.kind === 'sending'} onClick={() => setStep({ kind: 'form' })}>취소</button>
          </div>
        </fieldset>
      )}
      {step.kind === 'failed' && <Failure failure={step.failure} />}
    </div>
  );
}

const NOT_OWN: Record<TradingReleaseOrder['why'], string> = {
  '': '',
  price: '봇의 주문이 아님(지정가로는 체결될 수 없는 가격)',
  quantity: '봇의 주문이 아님(수량이 다름)',
  bot: '정정하기 전의 봇의 주문',
};

/** An order at the broker in one line: when, the shares and the average price. */
function orderText(order: TradingBrokerOrder, currency: 'KRW' | 'USD'): string {
  const filled = order.filledQuantity === order.quantity ? `${order.quantity}주 체결` : `${order.quantity}주 중 ${order.filledQuantity}주 체결`;
  return `${whenLabel(order.at)} · ${filled}${order.filledQuantity > 0 ? ` · 평균 ${priceText(order.avgPrice, currency)}` : ''}`;
}

/**
 * The broker's orders of a stuck one's symbol and side the ledger does not know, and the stuck one itself when it
 * was changed in the app: the owner checks the ones he placed there himself. Nothing is shown when there are none.
 */
function OwnOrders({ intent, own, disabled, onChange }: {
  intent: TradingIntent;
  own: readonly string[];
  disabled: boolean;
  onChange(own: readonly string[]): void;
}) {
  const [orders, setOrders] = useState<TradingReleaseOrder[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const load = useCallback(() => {
    setError(null);
    getReleaseOrders(intent.id).then(setOrders, (err: unknown) => setError(tradingFailure(err, 'release').message));
  }, [intent.id]);
  useEffect(load, [load]);
  if (error !== null) {
    return (
      <div className="trading-orders">
        <p className="trading-note">{error}</p>
        <button type="button" className="pill" disabled={disabled} onClick={load}>주문 내역 다시 읽기</button>
      </div>
    );
  }
  if (orders === null) return <p className="trading-note">증권사 주문 내역을 읽는 중입니다.</p>;
  if (orders.length === 0) return null;
  return (
    <fieldset className="trading-orders" disabled={disabled}>
      <legend>
        증권사에 있는 같은 방향의 주문입니다. 이 가운데 내가 앱에서 따로 낸 주문을 고르세요.
        {orders.some((o) => o.why === 'bot') && ' 앱에서 정정한 주문이라 고르지 않은 주문의 체결을 봇의 주문 수량까지 합쳐 적습니다.'}
      </legend>
      <ul>
        {orders.map((order) => (
          <li key={order.id}>
            {order.maybe ? (
              <label className="trading-check">
                <input type="checkbox" checked={own.includes(order.id)}
                  onChange={(event) => onChange(event.target.checked ? [...own, order.id] : own.filter((id) => id !== order.id))} />
                <span>{orderText(order, intent.currency)}</span>
              </label>
            ) : (
              <span className="trading-note">
                {orderText(order, intent.currency)} · {NOT_OWN[order.why]}
              </span>
            )}
          </li>
        ))}
      </ul>
    </fieldset>
  );
}

const partsText = (parts: readonly TradingHandPart[]) => parts.map((p) => `${p.sleeve} ${p.quantity}주`).join(' · ');

/**
 * The shares the owner sold in the broker's app: what the broker is short of against the ledger, read when asked
 * for, or at once while the engine has not reconciled.
 */
function HandSales({ status, onDone }: { status: TradingStatus; onDone(text: string): void }) {
  const [symbols, setSymbols] = useState<TradingHandSymbol[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [reading, setReading] = useState(false);
  const names = useStockNames((symbols ?? []).map((s) => s.symbol));
  const load = useCallback(() => {
    setReading(true);
    setError(null);
    getHandSales().then(setSymbols, (err: unknown) => setError(tradingFailure(err, 'hand').message)).finally(() => setReading(false));
  }, []);
  const apart = !status.reconciled;
  useEffect(() => { if (apart) load(); }, [apart, load]);
  return (
    <section className="trading-action" aria-label="앱에서 판 주식">
      <h3>앱에서 판 주식</h3>
      <p className="trading-note">
        봇이 산 주식을 증권사 앱에서 직접 팔았으면 여기에 적어 원장을 맞춥니다. 증권사 주문 내역에 있는 매도만, 모자란 수량까지만 적습니다.
      </p>
      {error !== null && <p className="trading-failure" role="alert">{error}</p>}
      {symbols !== null && error === null && symbols.length === 0 && <p className="trading-note">모자란 주식이 없습니다.</p>}
      {(symbols ?? []).map((s) => (
        <HandSaleForm key={`${s.symbol}/${s.ledger}/${s.orders.length}`} short={s} label={stockLabel(s.symbol, names.get(s.symbol))}
          usdKrw={status.usdKrw} onDone={(text) => { onDone(text); load(); void refreshTradingStatus(); }} />
      ))}
      <button type="button" className="pill" disabled={reading} onClick={load}>
        {reading ? '비교하는 중' : symbols === null ? '증권사 보유와 비교' : '다시 비교'}
      </button>
    </section>
  );
}

/** One symbol the broker is short of: the sale the owner picks, what it takes from which sleeve, a reason and a confirmation. */
function HandSaleForm({ short: s, label, usdKrw, onDone }: {
  short: TradingHandSymbol;
  label: string;
  usdKrw: number | null;
  onDone(text: string): void;
}) {
  const bookable = s.orders.filter((o) => o.sleeves.length > 0);
  const [step, setStep] = useState<Step>({ kind: 'form' });
  const [picked, setPicked] = useState('');
  const [rate, setRate] = useState(usdKrw === null ? '' : usdKrw.toFixed(2));
  const [reason, setReason] = useState('');
  const asking = step.kind === 'confirm' || step.kind === 'sending';
  const order = bookable.find((o) => o.id === picked);
  const dollars = s.currency === 'USD';
  const send = async () => {
    if (order === undefined) return;
    setStep({ kind: 'sending' });
    try {
      const { reconciled } = await bookHandSale(
        { symbol: s.symbol, orderId: order.id, sleeves: order.sleeves, ...(dollars ? { fx: Number(rate) } : {}) }, reason.trim());
      onDone(`${label}: 앱에서 판 주식을 원장에 적었습니다. ${reconciled
        ? '증권사와 맞습니다.' : '다음 확인(1분 안)에서 증권사와 다시 맞춰 보고, 맞으면 재개할 수 있습니다.'}`);
    } catch (err) {
      setStep({ kind: 'failed', failure: tradingFailure(err, 'hand') });
    }
  };
  return (
    <div className="trading-stuck">
      <p>
        <strong>{label} {s.short}주 모자람</strong>
        <span className="trading-note">원장 {s.ledger}주 · 증권사 {s.broker}주</span>
      </p>
      {s.blocked !== '' && <p className="trading-note">{s.blocked}</p>}
      {s.blocked === '' && s.unexplained > 0 && (
        <p className="trading-note">{s.unexplained}주는 최근 90일의 주문 내역으로 설명되지 않습니다. 증권사 앱에서 확인하세요.</p>
      )}
      {s.blocked === '' && bookable.length > 0 && (
        <form onSubmit={(event) => { event.preventDefault(); setStep({ kind: 'confirm' }); }}>
          <label>
            <span>증권사 앱에서 직접 판 주문</span>
            <select value={picked} required disabled={asking} onChange={(event) => setPicked(event.target.value)}>
              <option value="">고르세요</option>
              {bookable.map((o) => <option key={o.id} value={o.id}>{orderText(o, s.currency)}</option>)}
            </select>
          </label>
          {order !== undefined && (
            <p className="trading-note">
              뺄 묶음: {partsText(order.sleeves)}. 많이 든 묶음부터 뺍니다(같으면 이름 순서). 지금 보유는 {partsText(s.sleeves)}입니다.
            </p>
          )}
          {dollars && (
            <label>
              <span>적용할 환율(원/달러)</span>
              <input type="number" value={rate} min={0} step="any" required disabled={asking} onChange={(event) => setRate(event.target.value)} />
            </label>
          )}
          <label>
            <span>사유</span>
            <input type="text" value={reason} maxLength={200} required disabled={asking} onChange={(event) => setReason(event.target.value)} />
          </label>
          {!asking && <button type="submit" className="pill" disabled={order === undefined || reason.trim() === ''}>적기…</button>}
        </form>
      )}
      {asking && order !== undefined && (
        <fieldset className="trading-confirm" ref={intoView}>
          <legend>직접 판 것으로 원장에 적을까요? 한 번 적으면 고칠 수 없습니다.</legend>
          <p className="trading-note">{orderText(order, s.currency)}{dollars ? ` · 환율 ${asWritten(rate)}원` : ''}</p>
          <p className="trading-note">뺄 묶음: {partsText(order.sleeves)}</p>
          <p className="trading-note">손익은 판 날에 들어갑니다. 재개하면 전략이 이 종목을 다시 살 수 있습니다.</p>
          <p className="trading-note">사유: {reason.trim()}</p>
          <div className="actions">
            <button type="button" className="pill pill-primary" disabled={step.kind === 'sending'} onClick={() => void send()}>적기 확정</button>
            <button type="button" className="pill" disabled={step.kind === 'sending'} onClick={() => setStep({ kind: 'form' })}>취소</button>
          </div>
        </fieldset>
      )}
      {step.kind === 'failed' && <Failure failure={step.failure} />}
    </div>
  );
}

/** Why a resume cannot be sent now; null when it can. */
function resumeBlocked(status: TradingStatus): string | null {
  if (!status.running) return '이 서버에서 자동투자가 꺼져 있어 재개할 수 없습니다.';
  if (!status.reconciled) return '엔진이 증권사(페이퍼 브로커)와 대사를 마쳐야 재개할 수 있습니다. 보통 1분쯤 걸립니다. 그 뒤에도 그대로면 앱에서 직접 판 주식이 있는지 위에서 확인하세요.';
  return null;
}
