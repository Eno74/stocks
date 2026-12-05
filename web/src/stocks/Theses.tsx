import { type FormEvent, useEffect, useState } from 'react';
import { cancelStockThesis, createStockThesis, editStockThesisNote, getStockTheses } from './api.ts';
import { addDays } from './marketSchedule.ts';
import type { StockCurrency, StockThesis, ThesisDirection } from './model.ts';
import { formatPrice, formatRate, toneOf } from './stocks.ts';
import {
  daysLeftText,
  marketToday,
  NEWEST_FIRST,
  nextThesisSort,
  sortTheses,
  THESIS_DIRECTION_LABELS,
  THESIS_STATUS_LABELS,
  type ThesisSort,
  type ThesisSortKey,
  thesisDaysLeft,
  thesisGap,
  thesisOutcomeText,
  thesisReturn,
} from './theses.ts';
import { Card, CardState } from '../ui/Card.tsx';

const MAX_NOTE = 2000;

const RULES = '판정은 저장된 일봉 종가로만 합니다(장중 고가·저가는 보지 않음). 작성일 다음 거래일부터 기한일까지의 종가가 목표가에 닿거나 넘으면 달성, 기한일 이후의 일봉이 들어올 때까지 닿지 않으면 기한 만료입니다. 분할 등으로 수정 주가가 바뀌면 작성 시점 가격 기준으로 되돌려 비교합니다.';

type ThesesState = { key: string; list: StockThesis[] } | { key: string; error: string };

function messageOf(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

/** The account's theses (of one symbol, or all); `put` shows a written thesis without fetching again. */
export function useTheses(symbol: string | null) {
  const key = symbol ?? '';
  const [state, setState] = useState<ThesesState | null>(null);
  useEffect(() => {
    let current = true;
    getStockTheses(key === '' ? undefined : key).then(
      (list) => { if (current) setState({ key, list }); },
      (err: unknown) => { if (current) setState({ key, error: messageOf(err, '투자 가설을 가져오지 못했습니다.') }); },
    );
    return () => { current = false; };
  }, [key]);

  function put(thesis: StockThesis) {
    setState((s) => {
      if (s === null || s.key !== key || !('list' in s)) return s;
      const known = s.list.some((t) => t.id === thesis.id);
      return { key, list: known ? s.list.map((t) => (t.id === thesis.id ? thesis : t)) : [thesis, ...s.list] };
    });
  }

  return { state: state?.key === key ? state : null, put };
}

export type ThesesHandle = ReturnType<typeof useTheses>;

function rateText(ratio: number | null): string {
  return ratio === null ? '—' : formatRate(ratio * 100);
}

/**
 * The thesis half of the stock tab's 가설·알림 card: this symbol's open theses, the settled and canceled
 * ones folded under them, and the form for a new one behind a button.
 */
export function SymbolTheses({ symbol, price, currency, theses }: {
  symbol: string;
  price: number | null;
  currency: StockCurrency;
  theses: ThesesHandle;
}) {
  const { state, put } = theses;
  const [writing, setWriting] = useState(false);
  const list = state !== null && 'list' in state ? state.list : [];
  const open = list.filter((t) => t.status === 'open');
  const past = list.filter((t) => t.status !== 'open');
  return (
    <section className="stocks-plans-part" aria-label="투자 가설">
      <div className="stocks-plans-head">
        <h3>투자 가설</h3>
        <span className="stocks-sub stocks-plans-note">종가 기준 판정</span>
        <button type="button" className="stocks-plans-add" aria-expanded={writing} onClick={() => setWriting((on) => !on)}>
          {writing ? '닫기' : '+ 가설 쓰기'}
        </button>
      </div>
      {writing && (
        <ThesisForm key={symbol} symbol={symbol} price={price} currency={currency} onCreated={(thesis) => {
          put(thesis);
          setWriting(false);
        }} />
      )}
      {state === null ? (
        <CardState kind="loading">투자 가설을 불러오는 중입니다…</CardState>
      ) : 'error' in state ? (
        <CardState kind="error">{state.error}</CardState>
      ) : open.length === 0 ? (
        <CardState kind="empty">{past.length === 0 ? '이 종목에 적은 가설이 없습니다.' : '진행 중인 가설이 없습니다.'}</CardState>
      ) : (
        <ul className="stocks-theses">
          {open.map((t) => <ThesisItem key={t.id} thesis={t} onChange={put} />)}
        </ul>
      )}
      {past.length > 0 && (
        <details className="stocks-plans-more">
          <summary className="stocks-plans-toggle">지난 가설 {past.length}건</summary>
          <ul className="stocks-theses">
            {past.map((t) => <ThesisItem key={t.id} thesis={t} onChange={put} />)}
          </ul>
        </details>
      )}
      <details className="stocks-plans-more">
        <summary className="stocks-plans-toggle">판정 규칙</summary>
        <p className="stocks-sub">{RULES}</p>
      </details>
    </section>
  );
}

function ThesisForm({ symbol, price, currency, onCreated }: {
  symbol: string;
  price: number | null;
  currency: StockCurrency;
  onCreated(thesis: StockThesis): void;
}) {
  const today = marketToday(symbol, new Date());
  const [direction, setDirection] = useState<ThesisDirection>('up');
  const [target, setTarget] = useState('');
  const [deadline, setDeadline] = useState(() => addDays(today, 90));
  const [note, setNote] = useState('');
  const [state, setState] = useState<{ kind: 'idle' } | { kind: 'saving' } | { kind: 'failed'; message: string }>({ kind: 'idle' });

  async function submit(event: FormEvent) {
    event.preventDefault();
    const targetPrice = Number(target);
    let problem: string | null = null;
    if (!(targetPrice > 0)) problem = '목표가를 숫자로 적으세요.';
    else if (price !== null && direction === 'up' && targetPrice <= price) problem = '상승 가설의 목표가는 지금 가격보다 높아야 합니다.';
    else if (price !== null && direction === 'down' && targetPrice >= price) problem = '하락 가설의 목표가는 지금 가격보다 낮아야 합니다.';
    else if (!(deadline > today)) problem = '기한은 오늘보다 뒤여야 합니다.';
    if (problem !== null) {
      setState({ kind: 'failed', message: problem });
      return;
    }
    setState({ kind: 'saving' });
    try {
      onCreated(await createStockThesis({ symbol, direction, targetPrice, deadline, note }));
    } catch (err) {
      setState({ kind: 'failed', message: messageOf(err, '가설을 저장하지 못했습니다.') });
      return;
    }
    setTarget('');
    setNote('');
    setState({ kind: 'idle' });
  }

  return (
    <form className="stocks-thesis-form" onSubmit={(e) => void submit(e)}>
      {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */}
      <div className="stocks-segment" role="group" aria-label="방향">
        {(['up', 'down'] as const).map((d) => (
          <button key={d} type="button" aria-pressed={direction === d} onClick={() => setDirection(d)}>
            {THESIS_DIRECTION_LABELS[d]}
          </button>
        ))}
      </div>
      <label>
        <span className="stocks-sub">목표가 ({currency === 'KRW' ? '원' : '$'})</span>
        <input
          className="stocks-thesis-input"
          type="number"
          inputMode="decimal"
          min="0"
          step="any"
          required
          value={target}
          onChange={(e) => setTarget(e.target.value)}
        />
      </label>
      <label>
        <span className="stocks-sub">기한</span>
        <input
          className="stocks-thesis-input"
          type="date"
          min={addDays(today, 1)}
          required
          value={deadline}
          onChange={(e) => setDeadline(e.target.value)}
        />
      </label>
      <label className="is-wide">
        <span className="stocks-sub">근거 메모</span>
        <textarea className="stocks-thesis-input" rows={2} maxLength={MAX_NOTE} value={note} onChange={(e) => setNote(e.target.value)} />
      </label>
      <button type="submit" className="pill pill-primary" disabled={state.kind === 'saving'}>
        {state.kind === 'saving' ? '저장하는 중…' : '가설 저장'}
      </button>
      <p className="stocks-sub is-wide">
        시작 가격은 저장할 때 서버가 받은 시세{price === null ? '' : `(지금 ${formatPrice(price, currency)})`}로 고정됩니다. 저장한 뒤에는
        목표가·기한을 고칠 수 없고 메모만 고칠 수 있습니다.
      </p>
      {state.kind === 'failed' && <p className="cache-error is-wide" role="alert">{state.message}</p>}
    </form>
  );
}

/** One thesis of the stock tab's list, with its note editor and the cancel button of an open one. */
function ThesisItem({ thesis: t, onChange }: { thesis: StockThesis; onChange(thesis: StockThesis): void }) {
  const [draft, setDraft] = useState<string | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const price = (value: number) => formatPrice(value, t.currency);
  const ret = thesisReturn(t);
  const gap = thesisGap(t);

  async function write(send: () => Promise<StockThesis>) {
    setBusy(true);
    setError(null);
    try {
      onChange(await send());
      setDraft(null);
      setConfirming(false);
    } catch (err) {
      setError(messageOf(err, '저장하지 못했습니다.'));
    } finally {
      setBusy(false);
    }
  }

  return (
    <li className={`stocks-thesis is-${t.status}`}>
      <div className="stocks-thesis-head">
        <span className={`stocks-thesis-status is-${t.status}`}>{THESIS_STATUS_LABELS[t.status]}</span>
        <strong>{THESIS_DIRECTION_LABELS[t.direction]} · 목표 {price(t.targetPrice)}</strong>
        <span className="stocks-sub">시작 {price(t.startPrice)} ({t.startDate}) · 기한 {t.deadline}</span>
      </div>
      <p className="stocks-thesis-line">
        <span className="stocks-sub">{thesisOutcomeText(t)}</span>
        <span>수익률 <span className={`stock-${toneOf(ret)}`}>{rateText(ret)}</span></span>
        {t.status === 'open' && <span>목표까지 {rateText(gap)}</span>}
        {t.status === 'open' && <span>남은 기간 {daysLeftText(thesisDaysLeft(t, new Date()))}</span>}
      </p>
      {draft === null ? (
        t.note !== '' && <p className="stocks-thesis-note">{t.note}</p>
      ) : (
        <textarea
          className="stocks-thesis-input"
          aria-label="근거 메모"
          rows={3}
          maxLength={MAX_NOTE}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
        />
      )}
      <div className="stocks-thesis-actions">
        {draft === null ? (
          <button type="button" className="pill pill-quiet" disabled={busy} onClick={() => setDraft(t.note)}>메모 고치기</button>
        ) : (
          <>
            <button type="button" className="pill pill-primary" disabled={busy} onClick={() => void write(() => editStockThesisNote(t.id, draft))}>
              메모 저장
            </button>
            <button type="button" className="pill pill-quiet" disabled={busy} onClick={() => setDraft(null)}>그만두기</button>
          </>
        )}
        {t.status === 'open' && (confirming ? (
          <>
            <button type="button" className="pill pill-danger" disabled={busy} onClick={() => void write(() => cancelStockThesis(t.id))}>
              가설 취소 확인
            </button>
            <button type="button" className="pill pill-quiet" disabled={busy} onClick={() => setConfirming(false)}>돌아가기</button>
          </>
        ) : (
          <button type="button" className="pill pill-quiet" disabled={busy} onClick={() => setConfirming(true)}>가설 취소</button>
        ))}
      </div>
      {error !== null && <p className="cache-error" role="alert">{error}</p>}
    </li>
  );
}

const COLUMNS: readonly { key: Exclude<ThesisSortKey, 'created'>; label: string }[] = [
  { key: 'status', label: '상태' },
  { key: 'return', label: '현재 수익률' },
  { key: 'gap', label: '목표까지' },
  { key: 'days', label: '남은 일수' },
];

/** 내 투자 가설 card of the stocks home: every thesis of the account, sortable; a row opens the stock tab. */
export function ThesesOverviewCard({ selected, onOpen }: { selected: string | null; onOpen(symbol: string): void }) {
  const { state } = useTheses(null);
  const [sort, setSort] = useState<ThesisSort>(NEWEST_FIRST);
  const now = new Date();
  return (
    <Card
      title="내 투자 가설"
      meta={<span className="stocks-sub">저장된 일봉 종가로 판정 · 수익률은 작성 시점 가격 대비</span>}
      summary={state === null || 'error' in state ? undefined : `진행 중 ${state.list.filter((t) => t.status === 'open').length}건`}
    >
      {state === null ? (
        <CardState kind="loading">투자 가설을 불러오는 중입니다…</CardState>
      ) : 'error' in state ? (
        <CardState kind="error">{state.error}</CardState>
      ) : state.list.length === 0 ? (
        <CardState kind="empty">아직 적은 가설이 없습니다. 종목 탭의 투자 가설 카드에서 적을 수 있습니다.</CardState>
      ) : (
        <div className="stocks-theses-overview">
          <div className="stocks-table-wrap">
            <table className="stocks-table stocks-theses-table">
              <thead>
                <tr>
                  <th scope="col" aria-sort={sort.key === 'created' ? 'other' : undefined}>
                    <button type="button" className="stocks-sort" onClick={() => setSort(NEWEST_FIRST)} title="최근에 쓴 순서로">
                      종목
                    </button>
                  </th>
                  <th scope="col">시작 → 목표</th>
                  {COLUMNS.map(({ key, label }) => (
                    <th key={key} scope="col" className={key === 'status' ? 'is-left' : undefined} aria-sort={sort.key === key ? 'other' : undefined}>
                      <button type="button" className="stocks-sort" onClick={() => setSort((s) => nextThesisSort(s, key))}>
                        {label}
                        <span className="stocks-sort-mark" aria-hidden="true">
                          {sort.key === key ? (sort.reversed ? ' ▲' : ' ▼') : ''}
                        </span>
                      </button>
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {sortTheses(state.list, sort, now).map((t) => {
                  const price = (value: number) => formatPrice(value, t.currency);
                  const ret = thesisReturn(t);
                  return (
                    // The name button is the keyboard path; its click bubbles to the row.
                    <tr key={t.id} className={t.symbol === selected ? 'is-selected' : undefined} onClick={() => onOpen(t.symbol)}>
                      <td>
                        <button type="button" className="stocks-row-pick" aria-pressed={t.symbol === selected}>
                          <span className="stocks-name">{t.name}</span>
                          <span className="stocks-sub">{t.symbol} · {THESIS_DIRECTION_LABELS[t.direction]} · {t.startDate} 작성</span>
                        </button>
                      </td>
                      <td>
                        {price(t.startPrice)} → {price(t.targetPrice)}
                        <span className="stocks-sub stocks-theses-deadline">기한 {t.deadline}</span>
                      </td>
                      <td className="is-left">
                        <span className={`stocks-thesis-status is-${t.status}`}>{THESIS_STATUS_LABELS[t.status]}</span>
                        <span className="stocks-sub stocks-theses-outcome">{thesisOutcomeText(t)}</span>
                      </td>
                      <td className={`stock-${toneOf(ret)}`}>{rateText(ret)}</td>
                      <td>{rateText(thesisGap(t))}</td>
                      <td>{daysLeftText(thesisDaysLeft(t, now))}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          <p className="stocks-sub">
            {RULES} 목표까지는 마지막 종가에서 목표가까지 남은 폭, 남은 일수는 기한일까지의 달력 일수입니다. 열 머리를 누르면 정렬합니다.
          </p>
        </div>
      )}
    </Card>
  );
}
