import { type FormEvent, useEffect, useState } from 'react';
import { Drawer } from '../layout/Drawer.tsx';
import { stockLabel } from '../lib/format.ts';
import type { TradingIntent, TradingRelease, TradingStatus } from '../lib/model.ts';
import { HOME_HASH, TRADING_HASH } from '../lib/route.ts';
import { useStockNames } from './stockNames.ts';
import { priceText } from './tradingReport.ts';
import {
  ACTOR_LABEL,
  applyTradingState,
  closeTradingPanel,
  dropStuckIntent,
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
 * them the orders whose outcome is not known, which the owner releases the same way. A refused change
 * shows the server's reason. The address TRADING_HASH (the Discord /상태 reply links it) opens it.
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

type Step = { kind: 'form' } | { kind: 'confirm' } | { kind: 'sending' } | { kind: 'failed'; failure: TradingFailure };

function TradingPanelBody({ focus }: { focus: PanelFocus }) {
  const { status, error } = useTradingStatus();
  // The answer of the last change: its form is gone once the state moved (a halt shows the resume).
  const [notice, setNotice] = useState<string | null>(null);
  return (
    <Card title="자동투자" meta={status === null ? undefined : `거래일 ${status.tradingDay}`} className="trading-panel">
      {status === null ? (
        <p className="trading-note">{error ?? '상태를 읽는 중입니다.'}</p>
      ) : (
        <>
          <TradingFacts status={status} />
          {error !== null && <p className="trading-note">마지막 읽기 실패: {error}</p>}
          {notice !== null && <p className="trading-done" role="status">{notice}</p>}
          {status.halt !== 'halted' && <ChangeForm action="halt" confirming={focus === 'halt' && notice === null} onDone={setNotice} />}
          {status.stuckIntents.length > 0 && <StuckOrders status={status} onDone={setNotice} />}
          {status.halt !== 'active' && <ChangeForm action="resume" blocked={resumeBlocked(status)} onDone={setNotice} />}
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
    <div className="trading-failure" role="alert">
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
        <fieldset className="trading-confirm">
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
        증권사의 답을 받지 못해 이 종목의 주문을 막아 두었습니다. 증권사 앱의 주문 내역에서 이 주문을 찾아 나온 그대로 결과를 적으면 풀립니다.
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
  const dollars = intent.currency === 'USD';
  const asking = step.kind === 'confirm' || step.kind === 'sending';
  const order = `${label} ${intent.side === 'buy' ? '매수' : '매도'} ${intent.quantity}주`;
  const outcome: TradingRelease = result === 'filled'
    ? { filledQuantity: Number(shares), avgPrice: Number(price), ...(dollars ? { fx: Number(rate) } : {}) }
    : { filledQuantity: 0 };
  const confirm = (event: FormEvent) => {
    event.preventDefault();
    setStep({ kind: 'confirm' });
  };
  const send = async () => {
    setStep({ kind: 'sending' });
    try {
      await releaseOrder(intent.id, outcome, reason.trim());
      onDone(`${order}: 결과를 적고 풀었습니다. 정지 상태는 그대로입니다.`);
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
        <label>
          <span>사유</span>
          <input type="text" value={reason} maxLength={200} required disabled={asking} onChange={(event) => setReason(event.target.value)} />
        </label>
        {!asking && (
          <button type="submit" className="pill" disabled={blocked !== null || result === '' || reason.trim() === ''}>풀기…</button>
        )}
      </form>
      {asking && (
        <fieldset className="trading-confirm">
          <legend>이 결과로 주문을 끝낼까요? 한 번 적으면 고칠 수 없습니다.</legend>
          <p className="trading-note">
            {result === 'filled'
              ? `${intent.quantity}주 중 ${outcome.filledQuantity}주 체결 · 평균 ${dollars
                ? `$${asWritten(price)} · 환율 ${asWritten(rate)}원` : `${asWritten(price)}원`}`
              : `${intent.quantity}주 중 체결 없음`}
          </p>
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

/** Why a resume cannot be sent now; null when it can. */
function resumeBlocked(status: TradingStatus): string | null {
  if (!status.running) return '이 서버에서 자동투자가 꺼져 있어 재개할 수 없습니다.';
  if (!status.reconciled) return '엔진이 증권사(페이퍼 브로커)와 대사를 마쳐야 재개할 수 있습니다. 서버가 뜬 뒤 1분쯤 걸립니다.';
  return null;
}
