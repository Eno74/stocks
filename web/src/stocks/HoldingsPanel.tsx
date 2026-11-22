import { type FormEvent, useEffect, useState } from 'react';
import {
  createStockAccount,
  deleteStockAccount,
  deleteStockLink,
  getStockLinks,
  putStockLink,
  renameStockAccount,
} from '../lib/api.ts';
import { caches } from '../lib/cache.ts';
import type { ManualAccount, StockBroker, StockLinkBroker, StockLinkList } from '../lib/model.ts';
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
        <p className="card-note">아직 자료를 가져오지 않았습니다.</p>
        <CacheStatus cached={portfolio} label="보유 자료" />
        <BrokerLinks />
        <ManualAccounts />
      </div>
    );
  }

  const totals = portfolioTotals(p);
  const hasUsd = p.accounts.some((a) => a.holdings.some((h) => h.currency === 'USD'));
  const connected = (on: boolean) => (on ? '연결됨' : '연결 안 됨');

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
        <p className="card-note">달러 자산은 1달러 = {RATE_KRW.format(p.usdKrw)}원으로 환산했습니다.</p>
      )}
      {totals.excludedUsd && <p className="card-note">환율을 받지 못해 달러 보유분은 합계에서 뺐습니다.</p>}
      {totals.unpriced > 0 && <p className="card-note">시세를 받지 못한 {totals.unpriced}종목은 합계에서 뺐습니다.</p>}
      <p className="stocks-sub">
        토스증권: {connected(p.brokers.toss)} · 한국투자증권: {connected(p.brokers.kis)}
      </p>
      <CacheStatus cached={portfolio} label="보유 자료" />
      {p.accounts.map((account) => (
        <section key={account.id} className="stocks-account" aria-label={account.name}>
          <h2 className="card-title">
            {account.name} <span className="stocks-sub">{BROKER_LABELS[account.broker]}</span>
          </h2>
          {account.error === 'pending' ? (
            <p className="card-note">연결을 저장했습니다. 이 증권사의 보유 조회는 아직 지원하지 않습니다.</p>
          ) : account.error !== null ? (
            <p className="cache-error">이 계좌를 가져오지 못했습니다.</p>
          ) : account.holdings.length === 0 ? (
            <p className="card-note">보유 종목이 없습니다.</p>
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
      <BrokerLinks />
      <ManualAccounts />
    </div>
  );
}

const EMPTY_LINK_INPUT = { appKey: '', appSecret: '' };

/**
 * This account's broker links: the server's own keys (stocks owner only) and keys the account saved.
 * Keys are sent once and stored encrypted by the server; they are never shown again or kept in the browser.
 */
function BrokerLinks() {
  const [list, setList] = useState<StockLinkList | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [state, setState] = useState<SaveState>({ kind: 'idle' });
  const [input, setInput] = useState(EMPTY_LINK_INPUT);
  const saving = state.kind === 'saving';

  async function load(): Promise<boolean> {
    try {
      setList(await getStockLinks());
      setLoadError(null);
      return true;
    } catch (err) {
      setLoadError(errorMessage(err));
      return false;
    }
  }

  // biome-ignore lint/correctness/useExhaustiveDependencies: load once when the panel opens
  useEffect(() => {
    void load();
  }, []);

  /** Runs one write, then reloads the links and what the accounts feed. */
  async function save(write: () => Promise<void>): Promise<boolean> {
    setState({ kind: 'saving' });
    try {
      await write();
    } catch (err) {
      setState({ kind: 'failed', message: errorMessage(err) });
      return false;
    }
    const [links, ledger] = await Promise.all([load(), refreshLedger()]);
    setState({ kind: links && ledger ? 'saved' : 'saved-not-refreshed' });
    return true;
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    const sent = { appKey: input.appKey.trim(), appSecret: input.appSecret.trim(), account: '' };
    if (await save(() => putStockLink('toss', sent))) setInput(EMPTY_LINK_INPUT);
  }

  function remove(target: StockLinkBroker) {
    if (!confirm(`${BROKER_LABELS[target]} 연결과 저장한 키를 삭제할까요?`)) return;
    void save(() => deleteStockLink(target));
  }

  const linked = new Set(list?.links.map((link) => link.broker));
  const canSubmit = !saving && input.appKey.trim() !== '' && input.appSecret.trim() !== '';

  return (
    <section className="stocks-manual-accounts" aria-label="증권사 연결">
      <h2 className="card-title">증권사 연결</h2>
      {loadError !== null && <p className="cache-error">연결 목록을 가져오지 못했습니다. {loadError}</p>}
      {list !== null && list.links.length > 0 && (
        <ul className="stocks-rows">
          {list.links.map((link) => (
            <li key={link.broker} className="stocks-row">
              <span className="stocks-name">
                {BROKER_LABELS[link.broker]}
                {link.accountHint !== null && ` ··${link.accountHint}`}
              </span>
              {link.source === 'server' ? (
                <span className="stocks-sub">서버 키로 연결됨</span>
              ) : (
                <>
                  <span className="stocks-sub">직접 연결함</span>
                  <button type="button" className="pill pill-danger" disabled={saving} onClick={() => remove(link.broker)}>
                    연결 해제
                  </button>
                </>
              )}
            </li>
          ))}
        </ul>
      )}
      {list !== null && !list.storable && (
        <p className="card-note">서버에 계좌 연결용 암호화 키가 없어 새 연결을 저장할 수 없습니다.</p>
      )}
      {list?.storable === true && (
        <form className="stocks-inline-form" onSubmit={submit} autoComplete="off">
          <span className="stocks-name">{BROKER_LABELS.toss}</span>
          <input
            aria-label="앱 키"
            placeholder="앱 키"
            type="password"
            autoComplete="new-password"
            maxLength={512}
            value={input.appKey}
            disabled={saving}
            onChange={(event) => setInput({ ...input, appKey: event.target.value })}
          />
          <input
            aria-label="앱 시크릿"
            placeholder="앱 시크릿"
            type="password"
            autoComplete="new-password"
            maxLength={512}
            value={input.appSecret}
            disabled={saving}
            onChange={(event) => setInput({ ...input, appSecret: event.target.value })}
          />
          <button type="submit" className="pill pill-primary" disabled={!canSubmit}>
            {linked.has('toss') ? '키 바꾸기' : '연결'}
          </button>
        </form>
      )}
      <p className="card-note">
        조회 전용입니다. 서버는 잔고·체결 내역만 읽고 주문은 보내지 않습니다. 키는 서버에 암호화해 저장하며 다시 보여 주지 않습니다.
        한국투자증권은 주문 권한이 있는 키만 발급되므로 계좌 조회 기능이 생길 때까지 연결을 받지 않습니다.
      </p>
      {saving && <Toast>서버에 저장하는 중입니다…</Toast>}
      <SaveMessage state={state} />
    </section>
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
      <h2 className="card-title">직접 입력 계좌</h2>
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
