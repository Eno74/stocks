import { type FormEvent, useState } from 'react';
import { createStockAccount, deleteStockAccount, renameStockAccount } from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import type { ManualAccount, StockBroker } from '../lib/model.ts';
import { requestRefresh } from '../lib/refresh.ts';
import { formatPrice, formatRate, portfolioTotals, toneOf } from '../lib/stocks.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus } from '../widgets/CacheStatus.tsx';
import { errorMessage, SaveMessage, type SaveState, Toast } from '../widgets/SaveStatus.tsx';
import { StockChange } from '../widgets/StockChange.tsx';

export const BROKER_LABELS: Readonly<Record<StockBroker, string>> = {
  toss: '토스증권',
  kis: '한국투자증권',
  manual: '직접 입력',
};

const QUANTITY = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 6 });
const RATE_KRW = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 2 });

/** Whole shares plainly; fractional ones with up to six decimals. */
export function formatQuantity(quantity: number): string {
  return QUANTITY.format(quantity);
}

/** Refreshes what a ledger change affects; true when both caches are fresh. */
export async function refreshLedger(): Promise<boolean> {
  const [ledger, portfolio] = await Promise.all([requestRefresh('stocksLedger'), requestRefresh('stocksPortfolio')]);
  return ledger && portfolio;
}

/** Holdings tab: totals in won, one table per account, and the hand-kept accounts. */
export function HoldingsPanel({ selected, onSelect }: { selected: string | null; onSelect(symbol: string): void }) {
  const portfolio = useCached(caches.stocksPortfolio);
  const p = portfolio.data;

  if (p === null) {
    return (
      <div className="stocks-holdings">
        <p className="stocks-note">아직 자료를 가져오지 않았습니다.</p>
        <CacheStatus cached={portfolio} label="보유 자료" />
        <ManualAccounts />
      </div>
    );
  }

  const totals = portfolioTotals(p);
  const hasUsd = p.accounts.some((a) => a.holdings.some((h) => h.currency === 'USD'));
  const connected = (on: boolean) => (on ? '연결됨' : '설정 안 됨');

  return (
    <div className="stocks-holdings">
      <dl className="stocks-totals">
        <div><dt>총 평가금액</dt><dd>{formatPrice(totals.value, 'KRW')}</dd></div>
        <div><dt>총 매입금액</dt><dd>{formatPrice(totals.cost, 'KRW')}</dd></div>
        <div>
          <dt>총 손익</dt>
          <dd><StockChange change={totals.profit} rate={totals.rate} currency="KRW" /></dd>
        </div>
      </dl>
      {hasUsd && p.usdKrw !== null && (
        <p className="stocks-note">달러 자산은 1달러 = {RATE_KRW.format(p.usdKrw)}원으로 환산했습니다.</p>
      )}
      {totals.excludedUsd && <p className="stocks-note">환율을 받지 못해 달러 보유분은 합계에서 뺐습니다.</p>}
      {totals.unpriced > 0 && <p className="stocks-note">시세를 받지 못한 {totals.unpriced}종목은 합계에서 뺐습니다.</p>}
      <p className="stocks-sub">
        토스증권 Open API: {connected(p.brokers.toss)} · 한국투자증권 Open API: {connected(p.brokers.kis)}
      </p>
      <CacheStatus cached={portfolio} label="보유 자료" />
      {p.accounts.map((account) => (
        <section key={account.id} className="stocks-account" aria-label={account.name}>
          <h2>
            {account.name} <span className="stocks-sub">{BROKER_LABELS[account.broker]}</span>
          </h2>
          {account.error !== null ? (
            <p className="cache-error">이 계좌를 가져오지 못했습니다.</p>
          ) : account.holdings.length === 0 ? (
            <p className="stocks-note">보유 종목이 없습니다.</p>
          ) : (
            <div className="stocks-table-wrap">
              <table className="stocks-table">
                <thead>
                  <tr>
                    <th scope="col">종목</th>
                    <th scope="col">수량</th>
                    <th scope="col">평균단가</th>
                    <th scope="col">현재가</th>
                    <th scope="col">평가금액</th>
                    <th scope="col">손익</th>
                    <th scope="col">수익률</th>
                  </tr>
                </thead>
                <tbody>
                  {account.holdings.map((h) => (
                    <tr
                      key={h.symbol}
                      className={h.symbol === selected ? 'is-selected' : undefined}
                      onClick={() => onSelect(h.symbol)}
                    >
                      <th scope="row">
                        <button type="button" className="stocks-row-pick" onClick={() => onSelect(h.symbol)}>
                          <span className="stocks-name">{h.name}</span>
                          <span className="stocks-sub">{h.symbol}</span>
                        </button>
                      </th>
                      <td>{formatQuantity(h.quantity)}</td>
                      <td>{formatPrice(h.averagePrice, h.currency)}</td>
                      <td>{h.price === null ? '—' : formatPrice(h.price, h.currency)}</td>
                      <td>{h.marketValue === null ? '—' : formatPrice(h.marketValue, h.currency)}</td>
                      <td className={`stock-${toneOf(h.profitLoss)}`}>
                        {h.profitLoss === null ? '—' : formatPrice(h.profitLoss, h.currency)}
                      </td>
                      <td className={`stock-${toneOf(h.profitRate)}`}>{formatRate(h.profitRate)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      ))}
      <ManualAccounts />
    </div>
  );
}

/** Add, rename and delete hand-kept accounts. */
function ManualAccounts() {
  const accounts = useCached(caches.stocksAccounts);
  const [state, setState] = useState<SaveState>({ kind: 'idle' });
  const [newName, setNewName] = useState('');
  const [renaming, setRenaming] = useState<{ id: number; name: string } | null>(null);
  const saving = state.kind === 'saving';

  /** Runs one write; returns false when the server rejected it. */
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

  async function add(event: FormEvent) {
    event.preventDefault();
    const name = newName.trim();
    if (name === '') return;
    if (await save(() => createStockAccount(name))) setNewName('');
  }

  async function rename(event: FormEvent) {
    event.preventDefault();
    if (renaming === null) return;
    const { id, name } = renaming;
    if (await save(() => renameStockAccount(id, name.trim()))) setRenaming(null);
  }

  function remove(account: ManualAccount) {
    if (!confirm(`${account.name} 계좌와 그 매매 기록을 모두 삭제할까요?`)) return;
    void save(() => deleteStockAccount(account.id));
  }

  return (
    <section className="stocks-manual-accounts" aria-label="직접 입력 계좌">
      <h2>직접 입력 계좌</h2>
      <CacheStatus cached={accounts} label="직접 입력 계좌" />
      {(accounts.data ?? []).length > 0 && (
        <ul className="stocks-rows">
          {(accounts.data ?? []).map((account) =>
            renaming?.id === account.id ? (
              <li key={account.id} className="stocks-row">
                <form className="stocks-inline-form" onSubmit={rename}>
                  <input
                    aria-label="새 계좌 이름"
                    maxLength={40}
                    value={renaming.name}
                    disabled={saving}
                    onChange={(event) => setRenaming({ id: account.id, name: event.target.value })}
                  />
                  <button type="submit" className="pill pill-primary" disabled={saving}>저장</button>
                  <button type="button" className="pill pill-quiet" disabled={saving} onClick={() => setRenaming(null)}>
                    취소
                  </button>
                </form>
              </li>
            ) : (
              <li key={account.id} className="stocks-row">
                <span className="stocks-name">{account.name}</span>
                <button
                  type="button"
                  className="pill pill-quiet"
                  disabled={saving}
                  onClick={() => setRenaming({ id: account.id, name: account.name })}
                >
                  이름 바꾸기
                </button>
                <button type="button" className="pill pill-danger" disabled={saving} onClick={() => remove(account)}>
                  삭제
                </button>
              </li>
            ),
          )}
        </ul>
      )}
      <form className="stocks-inline-form" onSubmit={add}>
        <input
          aria-label="계좌 이름"
          placeholder="예: 미래에셋증권"
          maxLength={40}
          value={newName}
          disabled={saving}
          onChange={(event) => setNewName(event.target.value)}
        />
        <button type="submit" className="pill pill-primary" disabled={saving || newName.trim() === ''}>
          계좌 추가
        </button>
      </form>
      {saving && <Toast>서버에 저장하는 중입니다…</Toast>}
      <SaveMessage state={state} />
    </section>
  );
}
