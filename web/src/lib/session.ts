// Whether this device may use the service. There is no sign-in: the server answers only the tailnet
// login it allows (tailscale serve adds it to every request), and GET /api/auth/me names its account.
import { useSyncExternalStore } from 'react';
import { getAccount, isAccount, setDeniedHandler } from './api.ts';
import { clearAccountCaches } from './cache.ts';
import type { Account } from './model.ts';
import { defineStore, type Store } from './store.ts';
import { clearTradingStatus } from './trading.ts';
import { useStore } from './useCached.ts';

export type Session =
  | { kind: 'checking' }
  | { kind: 'allowed'; account: Account }
  | { kind: 'denied' }
  | { kind: 'offline'; message: string };

export const accountStore: Store<Account | null> = defineStore<Account | null>('stocks:account', null, (raw) =>
  isAccount(raw) ? { id: raw.id, email: raw.email } : undefined);

let session: Session = { kind: 'checking' };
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
  if (session.kind === 'allowed') return session.account;
  if (session.kind === 'denied') return null;
  return accountStore.get();
}

export function canRefresh(): boolean {
  return session.kind === 'allowed' || (session.kind === 'offline' && accountStore.get() !== null);
}

function clearAccountData(): void {
  clearAccountCaches();
  clearTradingStatus();
  accountStore.set(null);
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
      setSession({ kind: 'offline', message: '서버에 연결하지 못했습니다. 연결되면 다시 확인합니다.' });
      return session;
    }
    if (account === null) {
      clearAccountData();
      setSession({ kind: 'denied' });
    } else {
      if (version !== sessionVersion) return session;
      if (accountStore.get()?.id !== account.id ||
        (session.kind === 'allowed' && session.account.id !== account.id)) clearAccountCaches();
      accountStore.set(account);
      setSession({ kind: 'allowed', account });
    }
    return session;
  })().finally(() => {
    checking = null;
  });
  return checking;
}

export function watchSession(): () => void {
  setDeniedHandler(() => {
    if (session.kind === 'denied') return;
    sessionVersion += 1;
    setSession({ kind: 'denied' });
    clearAccountData();
  });
  const onStorage = (event: StorageEvent) => {
    if (event.key === accountStore.key || event.key === null) void checkSession();
  };
  const attached = typeof addEventListener === 'function';
  if (attached) addEventListener('storage', onStorage);
  return () => {
    setDeniedHandler(null);
    if (attached) removeEventListener('storage', onStorage);
  };
}

export function useActiveAccount(): { session: Session; account: Account | null } {
  const current = useSyncExternalStore(subscribeSession, getSession);
  const stored = useStore(accountStore);
  const account = current.kind === 'allowed' ? current.account : current.kind === 'denied' ? null : stored;
  return { session: current, account };
}
