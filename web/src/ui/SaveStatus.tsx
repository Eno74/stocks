import { type ReactNode, useEffect, useState } from 'react';
import { createPortal } from 'react-dom';

export type SaveState =
  | { kind: 'idle' }
  | { kind: 'saving' }
  | { kind: 'saved' }
  /** The server accepted the change, but re-fetching it into the cache failed. */
  | { kind: 'saved-not-refreshed' }
  | { kind: 'failed'; message: string };

/** How long a success message stays up; failures stay until the state changes. */
const SUCCESS_TOAST_MS = 3000;

export function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : '저장하지 못했습니다.';
}

/** One stack at the bottom of the page, shared by every toast so they never overlap. */
function toastStack(): HTMLElement {
  let stack = document.querySelector<HTMLElement>('.toast-stack');
  if (stack === null) {
    stack = document.createElement('div');
    stack.className = 'toast-stack';
    document.body.append(stack);
  }
  return stack;
}

/** A message shown as a popup at the bottom of the page. */
export function Toast({ alert = false, children }: { alert?: boolean; children: ReactNode }) {
  return createPortal(
    <p className={alert ? 'toast toast-alert' : 'toast'} role={alert ? 'alert' : 'status'}>
      {children}
    </p>,
    toastStack(),
  );
}

/** Outcome of a server write. A failed write is never shown as saved. */
export function SaveMessage({ state }: { state: SaveState }) {
  const [expired, setExpired] = useState<SaveState | null>(null);
  useEffect(() => {
    if (state.kind !== 'saved' && state.kind !== 'saved-not-refreshed') return;
    const timer = window.setTimeout(() => setExpired(state), SUCCESS_TOAST_MS);
    return () => window.clearTimeout(timer);
  }, [state]);
  if (expired === state) return null;

  switch (state.kind) {
    case 'saved':
      return <Toast>서버에 저장했습니다.</Toast>;
    case 'saved-not-refreshed':
      return (
        <Toast>서버에는 저장했지만 최신 자료를 다시 가져오지 못했습니다. 화면에는 방금 저장한 값이 보입니다.</Toast>
      );
    case 'failed':
      return <Toast alert>저장하지 못했습니다. 입력한 내용은 그대로 남아 있습니다. {state.message}</Toast>;
    default:
      return null;
  }
}
