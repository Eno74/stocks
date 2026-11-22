import { type FormEvent, useState } from 'react';
import { createStockRule, deleteStockRule, updateStockRule } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import { kstToday } from '../lib/marketSchedule.ts';
import type { StockRule, StockRuleInput, StockRuleKind } from '../lib/model.ts';
import { requestRefresh } from '../lib/refresh.ts';
import {
  checkRules,
  checksOf,
  RULE_KIND_LABEL,
  RULE_STATUS_LABEL,
  type RuleCheck,
  type RuleStatus,
  ruleLine,
  worstStatus,
} from '../lib/rules.ts';
import { holdingRows } from '../lib/stocks.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus } from '../widgets/CacheStatus.tsx';
import { Card, CardState } from '../widgets/Card.tsx';
import { errorMessage, SaveMessage, type SaveState, Toast } from '../widgets/SaveStatus.tsx';

const KINDS: readonly StockRuleKind[] = ['stopLoss', 'weightCap', 'earningsBlackout', 'cashFloor'];

/** Short names for the holdings table's warning chips. */
const KIND_SHORT: Readonly<Record<StockRuleKind, string>> = {
  stopLoss: '손절선',
  weightCap: '비중 한도',
  earningsBlackout: '매수 금지',
  cashFloor: '현금',
};

const VALUE_FIELD: Readonly<Record<StockRuleKind, { label: string; max: number; step: string }>> = {
  stopLoss: { label: '평균 단가 대비 손실 (%)', max: 99.9, step: '0.1' },
  weightCap: { label: '최대 비중 (%)', max: 100, step: '0.1' },
  earningsBlackout: { label: '실적 발표 며칠 전부터 (일)', max: 60, step: '1' },
  cashFloor: { label: '최소 현금 비중 (%)', max: 99.9, step: '0.1' },
};

/** Rules, their checks over the cached portfolio and events, and the symbol names known to the page. */
export function useRuleChecks() {
  const rules = useCached(caches.stocksRules);
  const portfolio = useCached(caches.stocksPortfolio).data;
  const events = useCached(caches.stocksEvents).data?.events ?? null;
  const watchlist = useCached(caches.stocksWatchlist).data ?? [];
  const quotes = useCached(caches.stocksQuotes).data ?? [];
  const checks = checkRules(rules.data ?? [], { portfolio, events, watchlist, today: kstToday(new Date()) });
  const names = new Map<string, string>();
  for (const e of events ?? []) names.set(e.symbol, e.name);
  for (const q of quotes) names.set(q.symbol, q.name);
  for (const row of portfolio === null ? [] : holdingRows(portfolio)) names.set(row.symbol, row.name);
  const held = portfolio === null ? [] : holdingRows(portfolio).filter((row) => row.quantity > 0).map((row) => row.symbol);
  return { rules, checks, names, choices: [...new Set([...held, ...watchlist])] };
}

export function RuleStatusBadge({ status }: { status: RuleStatus }) {
  return <span className={`stocks-rule-status is-${status}`}>{RULE_STATUS_LABEL[status]}</span>;
}

/** Scope of a rule as text: one symbol's name, or what an every-symbol rule covers. */
function scopeText(rule: StockRule, names: ReadonlyMap<string, string>): string {
  if (rule.kind === 'cashFloor') return '전체 자산';
  if (rule.symbol !== null) return names.get(rule.symbol) ?? rule.symbol;
  return rule.kind === 'earningsBlackout' ? '관심·보유 전체' : '보유 전체';
}

/** Near and active rule chips of one symbol, for the holdings table's 변화·경고 column. */
export function RuleAlerts({ checks, symbol }: { checks: readonly RuleCheck[]; symbol: string }) {
  const alerts = checksOf(checks, symbol).filter((c) => c.status === 'near' || c.status === 'active');
  if (alerts.length === 0) return null;
  return (
    <span className="stocks-rule-alerts">
      {alerts.map((c) => (
        <span key={c.rule.id} className={`stocks-rule-status is-${c.status}`} title={`${ruleLine(c.rule)} · ${c.detail}`}>
          {KIND_SHORT[c.rule.kind]} {RULE_STATUS_LABEL[c.status]}
        </span>
      ))}
    </span>
  );
}

/** Every rule that covers one symbol, with its status; for the stock tab's 내 보유 · 규칙 card. */
export function SymbolRules({ symbol }: { symbol: string }) {
  const { rules, checks } = useRuleChecks();
  const mine = checksOf(checks, symbol);
  if (rules.data === null) return <CardState kind="empty">규칙을 아직 가져오지 않았습니다.</CardState>;
  if (mine.length === 0) return <p className="card-note">이 종목에 걸린 규칙이 없습니다. 홈 '내 규칙 감시'에서 정합니다.</p>;
  return (
    <ul className="stocks-rule-list" aria-label="이 종목 규칙">
      {mine.map((c) => (
        <li key={c.rule.id} className="stocks-rule-row">
          <RuleStatusBadge status={c.status} />
          <span className="stocks-rule-text">
            <span>{ruleLine(c.rule)}{c.rule.symbol === null && <span className="stocks-sub"> · 전체 규칙</span>}</span>
            <span className="stocks-sub">{c.detail}</span>
          </span>
        </li>
      ))}
    </ul>
  );
}

/** Home card: each rule's worst status with the symbols that are near or past it, or the rule editor. */
export function RulesCard({ onOpen }: { onOpen(symbol: string): void }) {
  const [view, setView] = useState<'watch' | 'edit'>('watch');
  const { rules, checks, names, choices } = useRuleChecks();
  const list = rules.data ?? [];

  return (
    <Card
      title="내 규칙 감시"
      actions={
        /* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */
        <div className="stocks-segment" role="group" aria-label="보기">
          <button type="button" aria-pressed={view === 'watch'} onClick={() => setView('watch')}>감시</button>
          <button type="button" aria-pressed={view === 'edit'} onClick={() => setView('edit')}>편집</button>
        </div>
      }
    >
      <CacheStatus cached={rules} label="내 규칙" />
      {view === 'edit' ? (
        <RuleEditor rules={list} names={names} choices={choices} />
      ) : rules.data === null ? (
        <CardState kind="empty">아직 자료를 가져오지 않았습니다.</CardState>
      ) : list.length === 0 ? (
        <CardState kind="empty">규칙이 없습니다. '편집'에서 손절선·비중 한도·실적 전 매수 금지·최소 현금 비중을 정하세요.</CardState>
      ) : (
        <ul className="stocks-rule-list">
          {list.map((rule) => {
            const own = checks.filter((c) => c.rule.id === rule.id);
            const flagged = own.filter((c) => c.status !== 'ok');
            const single = rule.symbol !== null || rule.kind === 'cashFloor' ? own[0] : undefined;
            return (
              <li key={rule.id} className="stocks-rule-row">
                <RuleStatusBadge status={worstStatus(own.map((c) => c.status))} />
                <span className="stocks-rule-text">
                  <span>{ruleLine(rule)} <span className="stocks-sub">· {scopeText(rule, names)}</span></span>
                  {single !== undefined ? (
                    <span className="stocks-sub">{single.detail}</span>
                  ) : flagged.length === 0 ? (
                    <span className="stocks-sub">{own.length === 0 ? '해당 종목 없음' : `${own.length}종목 모두 정상`}</span>
                  ) : (
                    <ul className="stocks-rule-hits">
                      {flagged.map((c) => c.symbol !== null && (
                        <li key={c.symbol}>
                          <button type="button" className="stocks-rule-symbol" onClick={() => onOpen(c.symbol ?? '')}>
                            {names.get(c.symbol) ?? c.symbol}
                          </button>
                          <span className="stocks-sub">{c.detail} · {RULE_STATUS_LABEL[c.status]}</span>
                        </li>
                      ))}
                    </ul>
                  )}
                </span>
              </li>
            );
          })}
        </ul>
      )}
      <p className="stocks-sub">상태는 이 화면에만 표시합니다. 알림을 보내거나 주문하지 않습니다.</p>
    </Card>
  );
}

/** Form fields as typed; numbers stay text until submit. */
interface Draft {
  kind: StockRuleKind;
  symbol: string;
  value: string;
  cash: string;
}

function draftOf(rule: StockRule | undefined): Draft {
  return {
    kind: rule?.kind ?? 'stopLoss',
    symbol: rule?.symbol ?? '',
    value: rule === undefined ? '' : String(rule.value),
    cash: rule?.cash == null ? '' : String(rule.cash),
  };
}

/** The input the server accepts, or the reason it would not. */
function inputOf(draft: Draft): StockRuleInput | string {
  const value = Number(draft.value);
  const field = VALUE_FIELD[draft.kind];
  if (draft.value.trim() === '' || !(value > 0) || value > field.max) return `값은 0보다 크고 ${field.max} 이하여야 합니다.`;
  if (draft.kind === 'earningsBlackout' && !Number.isInteger(value)) return '일 수는 정수여야 합니다.';
  if (draft.kind !== 'cashFloor') return { kind: draft.kind, symbol: draft.symbol === '' ? null : draft.symbol, value, cash: null };
  const cash = Number(draft.cash.replaceAll(',', ''));
  if (draft.cash.trim() === '' || !(cash >= 0) || cash > 1e13) return '현금은 0원 이상이어야 합니다.';
  return { kind: 'cashFloor', symbol: null, value, cash };
}

/** Add, change and delete rules. */
function RuleEditor({ rules, names, choices }: {
  rules: readonly StockRule[];
  names: ReadonlyMap<string, string>;
  choices: readonly string[];
}) {
  const [state, setState] = useState<SaveState>({ kind: 'idle' });
  const [editing, setEditing] = useState<number | null>(null);
  const saving = state.kind === 'saving';

  /** Runs one write; returns false when the server rejected it, so the form stays open. */
  async function save(write: () => Promise<unknown>): Promise<boolean> {
    setState({ kind: 'saving' });
    try {
      await write();
    } catch (err) {
      setState({ kind: 'failed', message: errorMessage(err) });
      return false;
    }
    setState({ kind: (await requestRefresh('stocksRules')) ? 'saved' : 'saved-not-refreshed' });
    return true;
  }

  function remove(rule: StockRule) {
    if (!confirm(`'${ruleLine(rule)} · ${scopeText(rule, names)}' 규칙을 삭제할까요?`)) return;
    void save(() => deleteStockRule(rule.id));
  }

  return (
    <div className="stocks-rule-editor">
      {rules.length > 0 && (
        <ul className="stocks-rows">
          {rules.map((rule) => editing === rule.id ? (
            <li key={rule.id}>
              <RuleForm
                initial={rule}
                names={names}
                choices={choices}
                saving={saving}
                submitLabel="저장"
                onCancel={() => setEditing(null)}
                onSubmit={async (input) => {
                  const ok = await save(() => updateStockRule(rule.id, input));
                  if (ok) setEditing(null);
                  return ok;
                }}
              />
            </li>
          ) : (
            <li key={rule.id} className="stocks-row stocks-rule-edit-row">
              <span>{ruleLine(rule)} <span className="stocks-sub">· {scopeText(rule, names)}</span></span>
              <span className="stocks-actions">
                <button type="button" className="pill pill-quiet" disabled={saving} onClick={() => setEditing(rule.id)}>수정</button>
                <button type="button" className="pill pill-danger" disabled={saving} onClick={() => remove(rule)}>삭제</button>
              </span>
            </li>
          ))}
        </ul>
      )}
      <RuleForm names={names} choices={choices} saving={saving} submitLabel="규칙 추가" onSubmit={(input) => save(() => createStockRule(input))} />
      <p className="stocks-sub">종목을 고른 규칙은 같은 종류의 전체 규칙보다 우선합니다. 비중은 보유 표와 같이 보유 평가액 합계 기준이고, 현금 비중은 보유 평가액과 입력한 현금을 합친 금액 기준입니다.</p>
      {saving && <Toast>규칙을 서버에 저장하는 중입니다…</Toast>}
      <SaveMessage state={state} />
    </div>
  );
}

function RuleForm({ initial, names, choices, saving, submitLabel, onSubmit, onCancel }: {
  initial?: StockRule;
  names: ReadonlyMap<string, string>;
  choices: readonly string[];
  saving: boolean;
  submitLabel: string;
  onSubmit(input: StockRuleInput): Promise<boolean>;
  onCancel?(): void;
}) {
  const [draft, setDraft] = useState<Draft>(() => draftOf(initial));
  const [error, setError] = useState<string | null>(null);
  const set = (change: Partial<Draft>) => setDraft((current) => ({ ...current, ...change }));
  const field = VALUE_FIELD[draft.kind];
  // A stored rule on a symbol no longer held or watched keeps its own option.
  const options = draft.symbol === '' || choices.includes(draft.symbol) ? choices : [draft.symbol, ...choices];

  async function submit(event: FormEvent) {
    event.preventDefault();
    const input = inputOf(draft);
    if (typeof input === 'string') {
      setError(input);
      return;
    }
    setError(null);
    if ((await onSubmit(input)) && initial === undefined) setDraft(draftOf(undefined));
  }

  return (
    <form className="stocks-trade-form" onSubmit={submit}>
      <label>
        규칙
        <select value={draft.kind} disabled={saving} onChange={(e) => set({ kind: e.target.value as StockRuleKind })}>
          {KINDS.map((kind) => <option key={kind} value={kind}>{RULE_KIND_LABEL[kind]}</option>)}
        </select>
      </label>
      {draft.kind !== 'cashFloor' && (
        <label>
          대상
          <select value={draft.symbol} disabled={saving} onChange={(e) => set({ symbol: e.target.value })}>
            <option value="">{draft.kind === 'earningsBlackout' ? '관심·보유 전체' : '보유 전체'}</option>
            {options.map((s) => <option key={s} value={s}>{names.get(s) ?? s} ({s})</option>)}
          </select>
        </label>
      )}
      <label>
        {field.label}
        <input
          type="number"
          inputMode="decimal"
          min={0}
          max={field.max}
          step={field.step}
          value={draft.value}
          disabled={saving}
          onChange={(e) => set({ value: e.target.value })}
        />
      </label>
      {draft.kind === 'cashFloor' && (
        <label>
          지금 현금 (원)
          <input inputMode="numeric" value={draft.cash} disabled={saving} onChange={(e) => set({ cash: e.target.value })} />
        </label>
      )}
      {error !== null && <p className="cache-error" role="alert">{error}</p>}
      <div className="actions">
        <button type="submit" className="pill pill-primary" disabled={saving}>{submitLabel}</button>
        {onCancel !== undefined && (
          <button type="button" className="pill pill-quiet" disabled={saving} onClick={onCancel}>취소</button>
        )}
      </div>
    </form>
  );
}
