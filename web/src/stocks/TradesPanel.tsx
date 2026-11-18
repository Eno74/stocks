import { type FormEvent, useState } from 'react';
import { createManualTrade, deleteManualTrade, updateManualTrade } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import type { ManualAccount, ManualTradeInput, StockTrade } from '../lib/model.ts';
import { formatPrice, isStockSymbol, normalizeSymbol } from '../lib/stocks.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus } from '../widgets/CacheStatus.tsx';
import { errorMessage, SaveMessage, type SaveState, Toast } from '../widgets/SaveStatus.tsx';
import { BROKER_LABELS, formatQuantity, refreshLedger } from './HoldingsPanel.tsx';
import { StockSearch } from './StockSearch.tsx';

const MANUAL_PREFIX = 'manual:';

/** Form fields as typed; numbers stay text until submit. */
interface Draft {
  accountId: string;
  date: string;
  symbol: string;
  side: 'buy' | 'sell';
  quantity: string;
  price: string;
  fee: string;
}

function localToday(): string {
  const now = new Date();
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`;
}

/** Trades tab: broker fills of the last 90 days (read only) and the hand-kept ledger. */
export function TradesPanel() {
  const trades = useCached(caches.stocksTrades);
  const accounts = useCached(caches.stocksAccounts);
  const portfolio = useCached(caches.stocksPortfolio);
  const [state, setState] = useState<SaveState>({ kind: 'idle' });
  const [editing, setEditing] = useState<number | null>(null);
  const saving = state.kind === 'saving';
  const manualAccounts = accounts.data ?? [];

  function accountName(id: string, broker: StockTrade['broker']): string {
    if (id.startsWith(MANUAL_PREFIX)) {
      const own = manualAccounts.find((a) => a.id === Number(id.slice(MANUAL_PREFIX.length)));
      if (own !== undefined) return own.name;
    }
    return portfolio.data?.accounts.find((a) => a.id === id)?.name ?? BROKER_LABELS[broker];
  }

  /** Runs one write; returns false when it was rejected, so the form stays open. */
  async function save(write: () => Promise<unknown>): Promise<boolean> {
    setState({ kind: 'saving' });
    try {
      await write();
    } catch (err) {
      setState({ kind: 'failed', message: errorMessage(err) });
      return false;
    }
    setState({ kind: (await refreshLedger()) ? 'saved' : 'saved-not-refreshed' });
    return true;
  }

  function remove(trade: StockTrade) {
    const id = Number(trade.id.slice(MANUAL_PREFIX.length));
    if (!confirm(`${trade.date} ${trade.name} ${trade.side === 'buy' ? '매수' : '매도'} 기록을 삭제할까요?`)) return;
    void save(() => deleteManualTrade(id));
  }

  const list = trades.data?.trades ?? [];
  const failed = trades.data?.failed ?? [];

  return (
    <div className="stocks-trades">
      <p className="stocks-note">
        증권사 계좌는 최근 90일 체결 내역을 보여 줍니다(조회만). 직접 입력 계좌는 여기서 매매를 기록하면 보유가 계산됩니다.
      </p>
      {manualAccounts.length > 0 ? (
        <TradeForm
          accounts={manualAccounts}
          saving={saving}
          submitLabel="기록 추가"
          onSubmit={(input) => save(() => createManualTrade(input))}
        />
      ) : (
        <p className="stocks-note">직접 입력 계좌를 먼저 '보유' 탭에서 추가하세요.</p>
      )}
      {failed.length > 0 && (
        <p className="cache-error">가져오지 못한 계좌: {failed.map((id) => accountName(id, id.startsWith('kis') ? 'kis' : 'toss')).join(', ')}</p>
      )}
      <CacheStatus cached={trades} label="매매 기록" />
      {trades.data === null ? (
        <p className="stocks-note">아직 자료를 가져오지 않았습니다.</p>
      ) : list.length === 0 ? (
        <p className="stocks-note">매매 기록이 없습니다.</p>
      ) : (
        <div className="stocks-table-wrap">
          <table className="stocks-table">
            <thead>
              <tr>
                <th scope="col">날짜</th>
                <th scope="col">계좌</th>
                <th scope="col">종목</th>
                <th scope="col">구분</th>
                <th scope="col">수량</th>
                <th scope="col">단가</th>
                <th scope="col">금액</th>
                <th scope="col">수수료</th>
                <th scope="col"><span className="sr-only">관리</span></th>
              </tr>
            </thead>
            <tbody>
              {list.map((trade) => {
                const manualId = trade.broker === 'manual' ? Number(trade.id.slice(MANUAL_PREFIX.length)) : null;
                if (manualId !== null && editing === manualId) {
                  return (
                    <tr key={trade.id}>
                      <td colSpan={9}>
                        <TradeForm
                          accounts={manualAccounts}
                          saving={saving}
                          initial={trade}
                          submitLabel="저장"
                          onCancel={() => setEditing(null)}
                          onSubmit={async (input) => {
                            const ok = await save(() => updateManualTrade(manualId, input));
                            if (ok) setEditing(null);
                            return ok;
                          }}
                        />
                      </td>
                    </tr>
                  );
                }
                const money = (value: number | null) => (value === null ? '—' : formatPrice(value, trade.currency));
                return (
                  <tr key={trade.id}>
                    <td>{trade.date}</td>
                    <td>{accountName(trade.accountId, trade.broker)}</td>
                    <td>
                      <span className="stocks-name">{trade.name}</span> <span className="stocks-sub">{trade.symbol}</span>
                    </td>
                    <td className={trade.side === 'buy' ? 'stock-up' : 'stock-down'}>
                      {trade.side === 'buy' ? '매수' : '매도'}
                    </td>
                    <td>{formatQuantity(trade.quantity)}</td>
                    <td>{money(trade.price)}</td>
                    <td>{money(trade.amount)}</td>
                    <td>{money(trade.fee)}</td>
                    <td>
                      {manualId !== null && (
                        <span className="stocks-actions">
                          <button type="button" className="pill pill-quiet" disabled={saving} onClick={() => setEditing(manualId)}>
                            수정
                          </button>
                          <button type="button" className="pill pill-danger" disabled={saving} onClick={() => remove(trade)}>
                            삭제
                          </button>
                        </span>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {saving && <Toast>매매 기록을 서버에 저장하는 중입니다…</Toast>}
      <SaveMessage state={state} />
    </div>
  );
}

function TradeForm({
  accounts,
  saving,
  initial,
  submitLabel,
  onSubmit,
  onCancel,
}: {
  accounts: readonly ManualAccount[];
  saving: boolean;
  initial?: StockTrade;
  submitLabel: string;
  onSubmit(input: ManualTradeInput): Promise<boolean>;
  onCancel?(): void;
}) {
  const [draft, setDraft] = useState<Draft>(() => ({
    accountId: initial?.accountId.slice(MANUAL_PREFIX.length) ?? String(accounts[0]?.id ?? ''),
    date: initial?.date ?? localToday(),
    symbol: initial?.symbol ?? '',
    side: initial?.side ?? 'buy',
    quantity: initial === undefined ? '' : String(initial.quantity),
    price: initial?.price == null ? '' : String(initial.price),
    fee: initial?.fee == null ? '0' : String(initial.fee),
  }));
  const [error, setError] = useState<string | null>(null);
  const [searching, setSearching] = useState(false);
  const set = (change: Partial<Draft>) => setDraft((current) => ({ ...current, ...change }));

  async function submit(event: FormEvent) {
    event.preventDefault();
    const symbol = normalizeSymbol(draft.symbol);
    const quantity = Number(draft.quantity);
    const price = Number(draft.price);
    const fee = draft.fee.trim() === '' ? 0 : Number(draft.fee);
    if (!isStockSymbol(symbol)) {
      setError('종목 코드 형식이 올바르지 않습니다.');
      return;
    }
    if (!(quantity > 0) || !(price > 0)) {
      setError('수량과 단가는 0보다 커야 합니다.');
      return;
    }
    setError(null);
    const ok = await onSubmit({ accountId: Number(draft.accountId), date: draft.date, symbol, side: draft.side, quantity, price, fee });
    if (ok && initial === undefined) set({ symbol: '', quantity: '', price: '', fee: '0' });
  }

  return (
    <form className="stocks-trade-form" onSubmit={submit}>
      <label>
        계좌
        <select value={draft.accountId} disabled={saving} onChange={(e) => set({ accountId: e.target.value })}>
          {accounts.map((a) => <option key={a.id} value={a.id}>{a.name}</option>)}
        </select>
      </label>
      <label>
        날짜
        <input type="date" required value={draft.date} disabled={saving} onChange={(e) => set({ date: e.target.value })} />
      </label>
      <label>
        종목
        <span className="stocks-symbol-field">
          <input
            value={draft.symbol}
            placeholder="005930, AAPL"
            disabled={saving}
            onChange={(e) => set({ symbol: e.target.value })}
            onBlur={() => set({ symbol: normalizeSymbol(draft.symbol) })}
          />
          <button type="button" className="pill pill-quiet" onClick={() => setSearching(!searching)} aria-expanded={searching}>
            찾기
          </button>
        </span>
      </label>
      {searching && (
        <StockSearch
          onPick={(result) => {
            set({ symbol: result.symbol });
            setSearching(false);
          }}
        />
      )}
      <label>
        구분
        <select value={draft.side} disabled={saving} onChange={(e) => set({ side: e.target.value === 'sell' ? 'sell' : 'buy' })}>
          <option value="buy">매수</option>
          <option value="sell">매도</option>
        </select>
      </label>
      <label>
        수량
        <input inputMode="decimal" value={draft.quantity} disabled={saving} onChange={(e) => set({ quantity: e.target.value })} />
      </label>
      <label>
        단가
        <input inputMode="decimal" value={draft.price} disabled={saving} onChange={(e) => set({ price: e.target.value })} />
      </label>
      <label>
        수수료
        <input inputMode="decimal" value={draft.fee} disabled={saving} onChange={(e) => set({ fee: e.target.value })} />
      </label>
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
