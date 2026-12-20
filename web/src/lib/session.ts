import { useSyncExternalStore } from 'react';
import { getAccount, isAccount, logout, setUnauthorizedHandler } from './api.ts';
import { clearAccountCaches } from './cache.ts';
import type { Account } from './model.ts';
import { defineStore, type Store } from './store.ts';
import { clearTradingStatus } from './trading.ts';
import { useStore } from './useCached.ts';

export type Session =
  | { kind: 'checking' }
  | { kind: 'signedIn'; account: Account }
  | { kind: 'signedOut'; message: string | null }
  | { kind: 'offline'; message: string };

export const accountStore: Store<Account | null> = defineStore<Account | null>('stocks:account', null, (raw) =>
  isAccount(raw) ? { id: raw.id, email: raw.email } : undefined);

let session: Session = { kind: 'checking' };
let pendingMessage: string | null = null;
let checking: Promise<Session> | null = null;
let sessionVersion = 0;
const listeners = new Set<() => void>();

export function getSession(): Session {
  return session;
}

export function subscribeSession(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

function setSession(next: Session): void {
  session = next;
  for (const listener of listeners) listener();
}

export function activeAccount(): Account | null {
  if (session.kind === 'signedIn') return session.account;
  if (session.kind === 'signedOut') return null;
  return accountStore.get();
}

export function canRefresh(): boolean {
  return session.kind === 'signedIn' || (session.kind === 'offline' && accountStore.get() !== null);
}

function clearAccountData(): void {
  clearAccountCaches();
  clearTradingStatus();
  accountStore.set(null);
}

export function consumeLoginResult(): void {
  const params = new URLSearchParams(location.search);
  const result = params.get('login');
  if (result === null) return;
  params.delete('login');
  const search = params.toString();
  history.replaceState(history.state, '', location.pathname + (search ? `?${search}` : '') + location.hash);
  if (result === 'ok') clearAccountData();
  if (result === 'denied') pendingMessage = 'Google 로그인을 취소했습니다.';
  if (result === 'failed') pendingMessage = 'Google 로그인에 실패했습니다. 다시 시도해 주세요.';
  if (result === 'not_allowed') pendingMessage = '이 Google 계정은 이 서비스를 쓸 수 없습니다.';
}

export function checkSession(): Promise<Session> {
  if (checking !== null) return checking;
  const version = sessionVersion;
  checking = (async () => {
    let account: Account | null;
    try {
      account = await getAccount();
    } catch {
      if (version !== sessionVersion) return session;
      setSession({ kind: 'offline', message: '서버에서 로그인 상태를 확인하지 못했습니다. 연결되면 다시 확인합니다.' });
      return session;
    }
    if (account === null) {
      clearAccountData();
      setSession({ kind: 'signedOut', message: pendingMessage });
    } else {
      if (version !== sessionVersion) return session;
      if (accountStore.get()?.id !== account.id ||
        (session.kind === 'signedIn' && session.account.id !== account.id)) clearAccountCaches();
      accountStore.set(account);
      setSession({ kind: 'signedIn', account });
    }
    return session;
  })().finally(() => {
    checking = null;
    pendingMessage = null;
  });
  return checking;
}

export async function signOut(): Promise<boolean> {
  try {
    await logout();
  } catch {
    return false;
  }
  sessionVersion += 1;
  setSession({ kind: 'signedOut', message: null });
  clearAccountData();
  return true;
}

export function watchSession(): () => void {
  setUnauthorizedHandler(() => {
    if (session.kind === 'signedOut') return;
    sessionVersion += 1;
    setSession({ kind: 'signedOut', message: null });
    clearAccountData();
  });
  const onStorage = (event: StorageEvent) => {
    if (event.key === accountStore.key || event.key === null) void checkSession();
  };
  const attached = typeof addEventListener === 'function';
  if (attached) addEventListener('storage', onStorage);
  return () => {
    setUnauthorizedHandler(null);
    if (attached) removeEventListener('storage', onStorage);
  };
}

export function useActiveAccount(): { session: Session; account: Account | null } {
  const current = useSyncExternalStore(subscribeSession, getSession);
  const stored = useStore(accountStore);
  const account = current.kind === 'signedIn' ? current.account : current.kind === 'signedOut' ? null : stored;
  return { session: current, account };
}
