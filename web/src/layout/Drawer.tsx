import { type ReactNode, useEffect, useRef } from 'react';

interface Props {
  /** Names the drawer and its close button. */
  label: string;
  /** The edge it slides in from: the start (the watchlist) by default, or the end (the trading panel). */
  side?: 'start' | 'end';
  onClose(): void;
  children: ReactNode;
}

const FOCUSABLE = 'a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])';

/**
 * A modal panel sliding in from the left (or right) edge (styles/layout.css), shown while it is mounted. The page
 * behind it is inert and Tab wraps around inside it, so focus stays in the drawer; Escape, the close
 * button and a press on the dimmed page close it, and focus goes back to the control that opened it.
 */
export function Drawer({ label, side = 'start', onClose, children }: Props) {
  const dialog = useRef<HTMLDialogElement>(null);
  // A press counts as one on the backdrop only when it also started there (not a drag out of the panel).
  const pressedBackdrop = useRef(false);

  useEffect(() => {
    const element = dialog.current;
    if (element === null) return;
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    if (!element.open) element.showModal();
    // The close button rather than the search field, so a phone does not raise its keyboard.
    element.querySelector<HTMLElement>('.drawer-close')?.focus();
    return () => {
      element.close();
      if (opener?.isConnected) opener.focus();
    };
  }, []);

  return (
    <dialog
      ref={dialog}
      className={side === 'end' ? 'drawer drawer-end' : 'drawer'}
      aria-label={label}
      // A close from an effect re-run (StrictMode) arrives after the drawer opened again.
      onClose={() => { if (dialog.current?.open !== true) onClose(); }}
      onKeyDown={(event) => {
        if (event.key !== 'Tab') return;
        const shown = [...event.currentTarget.querySelectorAll<HTMLElement>(FOCUSABLE)].filter((item) => item.getClientRects().length > 0);
        const edge = event.shiftKey ? shown[0] : shown[shown.length - 1];
        if (edge === undefined || document.activeElement !== edge) return;
        event.preventDefault();
        (event.shiftKey ? shown[shown.length - 1] : shown[0])?.focus();
      }}
      onPointerDown={(event) => { pressedBackdrop.current = event.target === event.currentTarget; }}
      onClick={(event) => {
        if (pressedBackdrop.current && event.target === event.currentTarget) event.currentTarget.close();
      }}
    >
      <button type="button" className="card-control drawer-close" aria-label={`${label} 닫기`} title="닫기"
        onClick={() => dialog.current?.close()}>
        <svg viewBox="0 0 16 16" aria-hidden="true" className="is-stroke"><path d="M4 4l8 8M12 4l-8 8" /></svg>
      </button>
      {children}
    </dialog>
  );
}
