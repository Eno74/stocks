import { type FormEvent, useEffect, useState } from 'react';
import {
  ALERT_DIRECTION_LABELS, ALERT_RULES, alertConditionText, alertDirectionFor, alertStateText, MAX_PRICE_ALERTS, MAX_THESIS_NEAR,
  seoulTimeText, sortAlerts, validThesisNear,
} from './alerts.ts';
import { createPriceAlert, deletePriceAlert, getStockAlerts, setThesisNear } from './api.ts';
import type { PriceAlert, StockAlerts, StockCurrency } from './model.ts';
import { formatPrice, toneOf } from './stocks.ts';
import { caches } from '../lib/cache.ts';
import { formatFixed } from '../lib/format.ts';
import { useCached } from '../lib/useCached.ts';
import { Card, CardState } from '../ui/Card.tsx';

type AlertsState = { key: string; data: StockAlerts } | { key: string; error: string };

function messageOf(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

/** The alert settings with the price alerts of one symbol (or all); `update` applies a write without fetching again. */
export function useAlerts(symbol: string | null) {
  const key = symbol ?? '';
  const [state, setState] = useState<AlertsState | null>(null);
  useEffect(() => {
    let current = true;
    getStockAlerts(key === '' ? undefined : key).then(
      (data) => { if (current) setState({ key, data }); },
      (err: unknown) => { if (current) setState({ key, error: messageOf(err, '알림 설정을 가져오지 못했습니다.') }); },
    );
    return () => { current = false; };
  }, [key]);

  function update(change: (data: StockAlerts) => StockAlerts) {
    setState((s) => (s === null || s.key !== key || !('data' in s) ? s : { key, data: change(s.data) }));
  }

  return { state: state?.key === key ? state : null, update };
}

export type AlertsHandle = ReturnType<typeof useAlerts>;

function DeliveryNote({ delivery }: { delivery: boolean }) {
  if (delivery) return null;
  return (
    <p className="card-note">
      이 서버는 알림을 보내지 않습니다(디스코드 봇 또는 토스 시세가 설정되지 않음). 설정은 저장되고, 설정되면 그때부터 보냅니다.
    </p>
  );
}

/**
 * The alert half of the stock tab's 가설·알림 card: this symbol's price alerts and, behind a button, a
 * level to add (`adding` is the page's, which the stock header's 알림 추가 opens too).
 */
export function SymbolAlerts({ symbol, price, currency, alerts, adding, onAdding }: {
  symbol: string;
  price: number | null;
  currency: StockCurrency;
  alerts: AlertsHandle;
  adding: boolean;
  onAdding(open: boolean): void;
}) {
  const { state, update } = alerts;
  return (
    <section className="stocks-plans-part" aria-label="가격 알림">
      <div className="stocks-plans-head">
        <h3>가격 알림</h3>
        <span className="stocks-sub stocks-plans-note">디스코드 · 정규장 중</span>
        <button type="button" className="stocks-plans-add" aria-expanded={adding} onClick={() => onAdding(!adding)}>
          {adding ? '닫기' : '+ 알림 추가'}
        </button>
      </div>
      {state === null ? (
        <CardState kind="loading">알림을 불러오는 중입니다…</CardState>
      ) : 'error' in state ? (
        <CardState kind="error">{state.error}</CardState>
      ) : (
        <>
          <DeliveryNote delivery={state.data.delivery} />
          {adding && (
            <AlertForm
              key={symbol}
              symbol={symbol}
              price={price}
              currency={currency}
              onCreated={(alert) => {
                update((d) => ({ ...d, alerts: sortAlerts([...d.alerts, alert]) }));
                onAdding(false);
              }}
            />
          )}
          {state.data.alerts.length === 0 ? (
            <CardState kind="empty">이 종목에 건 알림이 없습니다.</CardState>
          ) : (
            <ul className="stocks-alerts">
              {state.data.alerts.map((a) => (
                <AlertItem key={a.id} alert={a} onDeleted={(id) => update((d) => ({ ...d, alerts: d.alerts.filter((x) => x.id !== id) }))} />
              ))}
            </ul>
          )}
        </>
      )}
      <details className="stocks-plans-more">
        <summary className="stocks-plans-toggle">알림 규칙</summary>
        <p className="stocks-sub">{ALERT_RULES}</p>
      </details>
    </section>
  );
}

function AlertForm({ symbol, price, currency, onCreated }: {
  symbol: string;
  price: number | null;
  currency: StockCurrency;
  onCreated(alert: PriceAlert): void;
}) {
  const [level, setLevel] = useState('');
  const [state, setState] = useState<{ kind: 'idle' } | { kind: 'saving' } | { kind: 'failed'; message: string }>({ kind: 'idle' });
  const value = Number(level);
  const direction = level === '' ? null : alertDirectionFor(value, price);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (!(value > 0)) {
      setState({ kind: 'failed', message: '알림 가격을 숫자로 적으세요.' });
      return;
    }
    if (price !== null && value === price) {
      setState({ kind: 'failed', message: '지금 가격과 다른 가격을 적으세요.' });
      return;
    }
    setState({ kind: 'saving' });
    try {
      onCreated(await createPriceAlert(symbol, value));
    } catch (err) {
      setState({ kind: 'failed', message: messageOf(err, '알림을 저장하지 못했습니다.') });
      return;
    }
    setLevel('');
    setState({ kind: 'idle' });
  }

  return (
    <form className="stocks-alert-form" onSubmit={(e) => void submit(e)}>
      <label>
        <span className="stocks-sub">알림 가격 ({currency === 'KRW' ? '원' : '$'})</span>
        <input
          className="stocks-thesis-input"
          type="number"
          inputMode="decimal"
          min="0"
          step="any"
          required
          value={level}
          onChange={(e) => setLevel(e.target.value)}
        />
      </label>
      <button type="submit" className="pill pill-primary" disabled={state.kind === 'saving'}>
        {state.kind === 'saving' ? '저장하는 중…' : '알림 추가'}
      </button>
      <p className="stocks-sub is-wide">
        {direction === null
          ? `지금 가격${price === null ? '' : `(${formatPrice(price, currency)})`}보다 높게 적으면 오를 때, 낮게 적으면 내릴 때 알립니다.`
          : `${formatPrice(value, currency)} ${ALERT_DIRECTION_LABELS[direction]}: 지금보다 ${direction === 'above' ? '올라' : '내려'} 닿으면 알립니다.`}
        {' '}방향은 저장할 때 서버가 받은 시세로 정합니다. 알림은 {MAX_PRICE_ALERTS}개까지입니다.
      </p>
      {state.kind === 'failed' && <p className="cache-error is-wide" role="alert">{state.message}</p>}
    </form>
  );
}

/** One alert with its state and a delete button; `onOpen` adds the name that opens the stock tab. */
function AlertItem({ alert: a, onDeleted, onOpen }: { alert: PriceAlert; onDeleted(id: number): void; onOpen?(symbol: string): void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function remove() {
    setBusy(true);
    setError(null);
    try {
      await deletePriceAlert(a.id);
      onDeleted(a.id);
    } catch (err) {
      setError(messageOf(err, '알림을 지우지 못했습니다.'));
      setBusy(false);
    }
  }

  return (
    <li className={a.armed ? 'stocks-alert' : 'stocks-alert is-fired'}>
      <div className="stocks-alert-head">
        {onOpen !== undefined && (
          <button type="button" className="stocks-row-pick" onClick={() => onOpen(a.symbol)}>
            <span className="stocks-name">{a.name}</span>
          </button>
        )}
        <strong>{alertConditionText(a)}</strong>
        <button type="button" className="pill pill-quiet" disabled={busy} onClick={() => void remove()}>지우기</button>
      </div>
      <span className="stocks-sub">{alertStateText(a)}</span>
      {error !== null && <p className="cache-error" role="alert">{error}</p>}
    </li>
  );
}

/** A fired alert counts as just rung for this long. */
const RUNG_MS = 24 * 3_600_000;

const hasRung = (alert: PriceAlert, now: number) => alert.firedAt !== null && now - Date.parse(alert.firedAt) < RUNG_MS;

/** The home 알림 card's id, where the top bar's rung-alert count leads. */
export const HOME_ALERTS_ID = 'home-alerts';

/** How often the top bar asks again whether an alert rang; the server checks the quotes every minute. */
const RUNG_POLL_MS = 5 * 60_000;

/**
 * The top bar's count of the alerts that rang in the last day, a link to the home 알림 card; nothing
 * while none rang (or the alerts could not be read). `onOpen` runs before the link moves to home.
 */
export function RungAlertsLink({ href, onOpen }: { href: string; onOpen(): void }) {
  const [count, setCount] = useState(0);
  useEffect(() => {
    let current = true;
    const read = () => getStockAlerts().then(
      (data) => { if (current) setCount(data.alerts.filter((a) => hasRung(a, Date.now())).length); },
      () => {},
    );
    void read();
    const timer = setInterval(() => void read(), RUNG_POLL_MS);
    return () => {
      current = false;
      clearInterval(timer);
    };
  }, []);
  if (count === 0) return null;
  return (
    <a className="pill pill-quiet top-alerts" href={href} aria-label={`울린 알림 ${count}건, 홈의 알림으로`} title="하루 안에 울린 알림" onClick={onOpen}>
      <svg viewBox="0 0 14 14" aria-hidden="true">
        <path d="M3.5 10V6.5a3.5 3.5 0 0 1 7 0V10l1 1h-9zM5.8 12.3a1.3 1.3 0 0 0 2.4 0" fill="none" stroke="currentColor" strokeWidth="1.3" strokeLinejoin="round" />
      </svg>
      <span className="num">{count}</span>
    </a>
  );
}

/**
 * 알림 card of the stocks home: every price alert on one line, those that rang in the last day first
 * with an amber dot and the price now, the waiting ones after with how far the price still has to go.
 * 알림 설정 opens the thesis distance and the delete buttons in place.
 */
export function AlertSettingsCard({ onOpen }: { onOpen(symbol: string): void }) {
  const { state, update } = useAlerts(null);
  const quotes = useCached(caches.stocksQuotes).data;
  const [setting, setSetting] = useState(false);
  const now = Date.now();
  const rang = (a: PriceAlert) => hasRung(a, now);
  const alerts = state === null || 'error' in state ? [] : state.data.alerts;
  const rung = alerts.filter(rang).sort((a, b) => Date.parse(b.firedAt ?? '') - Date.parse(a.firedAt ?? ''));
  const waiting = alerts.filter((a) => !rang(a));
  const priceOf = new Map((quotes ?? []).map((q) => [q.symbol, q] as const));
  const loaded = state !== null && 'data' in state;
  const counts = loaded ? `울린 것 ${rung.length}, 대기 ${alerts.filter((a) => a.armed).length}` : undefined;
  return (
    <Card
      id={HOME_ALERTS_ID}
      // Focus lands here when the top bar's count leads to it.
      tabIndex={-1}
      title="알림"
      meta={
        <>
          <span className="stocks-sub">{counts ?? '정규장에 디스코드로'}</span>
          {loaded && (
            <button type="button" className="card-meta-link" aria-expanded={setting} onClick={() => setSetting((on) => !on)}>
              {setting ? '설정 닫기' : '알림 설정'}
            </button>
          )}
        </>
      }
      summary={counts}
    >
      {state === null ? (
        <CardState kind="loading">알림을 불러오는 중입니다…</CardState>
      ) : 'error' in state ? (
        <CardState kind="error">{state.error}</CardState>
      ) : setting ? (
        <div className="stocks-alert-settings">
          <DeliveryNote delivery={state.data.delivery} />
          <ThesisNearForm
            key={state.data.thesisNear}
            saved={state.data.thesisNear}
            onSaved={(thesisNear) => update((d) => ({ ...d, thesisNear }))}
          />
          {alerts.length > 0 && (
            <ul className="stocks-alerts">
              {alerts.map((a) => (
                <AlertItem
                  key={a.id}
                  alert={a}
                  onOpen={onOpen}
                  onDeleted={(id) => update((d) => ({ ...d, alerts: d.alerts.filter((x) => x.id !== id) }))}
                />
              ))}
            </ul>
          )}
          <p className="stocks-sub">{ALERT_RULES}</p>
        </div>
      ) : (
        <>
          <DeliveryNote delivery={state.data.delivery} />
          {alerts.length === 0 ? (
            <CardState kind="empty">가격 알림이 없습니다. 종목 화면의 가설·알림에서 추가합니다.</CardState>
          ) : (
            <ul className="alert-list">
              {[...rung, ...waiting].map((a) => {
                const quote = priceOf.get(a.symbol);
                const isRung = rang(a);
                const left = quote === undefined || quote.price <= 0 ? null : Math.abs(a.price - quote.price) / quote.price * 100;
                return (
                  <li key={a.id} className={isRung ? 'alert-item is-rung' : a.armed ? 'alert-item' : 'alert-item is-off'}>
                    <span className="alert-dot" aria-hidden="true" />
                    <span className="alert-what">
                      <button type="button" className="alert-name" onClick={() => onOpen(a.symbol)}>{a.name}</button> {alertConditionText(a)}
                      <small>{isRung && a.firedAt !== null ? `${seoulTimeText(a.firedAt)}에 울림` : alertStateText(a)}</small>
                    </span>
                    <span className="alert-figure num">
                      {isRung
                        ? quote === undefined ? '—' : <span className={`stock-${toneOf(quote.changeRate)}`}>{formatPrice(quote.price, quote.currency)}</span>
                        : left === null || !a.armed ? '—' : `${formatFixed(left, 1)}% 남음`}
                    </span>
                  </li>
                );
              })}
            </ul>
          )}
        </>
      )}
    </Card>
  );
}

function ThesisNearForm({ saved, onSaved }: { saved: number; onSaved(value: number): void }) {
  const [draft, setDraft] = useState(String(saved));
  const [state, setState] = useState<{ kind: 'idle' } | { kind: 'saving' } | { kind: 'failed'; message: string }>({ kind: 'idle' });

  async function submit(event: FormEvent) {
    event.preventDefault();
    const value = Number(draft);
    if (draft.trim() === '' || !validThesisNear(value)) {
      setState({ kind: 'failed', message: `0에서 ${MAX_THESIS_NEAR} 사이의 숫자를 적으세요.` });
      return;
    }
    setState({ kind: 'saving' });
    try {
      await setThesisNear(value);
    } catch (err) {
      setState({ kind: 'failed', message: messageOf(err, '저장하지 못했습니다.') });
      return;
    }
    setState({ kind: 'idle' });
    onSaved(value);
  }

  return (
    <form className="stocks-alert-form" onSubmit={(e) => void submit(e)}>
      <label>
        <span className="stocks-sub">가설 목표 근접 거리 (%)</span>
        <input
          className="stocks-thesis-input"
          type="number"
          inputMode="decimal"
          min="0"
          max={MAX_THESIS_NEAR}
          step="0.5"
          required
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
        />
      </label>
      <button type="submit" className="pill pill-primary" disabled={state.kind === 'saving' || Number(draft) === saved}>
        {state.kind === 'saving' ? '저장하는 중…' : '저장'}
      </button>
      <p className="stocks-sub is-wide">
        {saved === 0 ? '가설 근접 알림은 꺼져 있습니다.' : `진행 중인 가설의 목표가까지 ${saved}% 안에 들면 알립니다.`} 0이면 끕니다.
      </p>
      {state.kind === 'failed' && <p className="cache-error is-wide" role="alert">{state.message}</p>}
    </form>
  );
}
