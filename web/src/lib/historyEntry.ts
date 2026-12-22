// What one browser history entry keeps in history.state, so going back to a screen shows it as it was left:
// the choices made on it and, when one of its links opened another screen, how far it was scrolled.
import { useEffect, useState } from 'react';
import { pushHash } from './route.ts';

const SCROLL = 'scroll';

function kept(): Record<string, unknown> {
  return (history.state ?? {}) as Record<string, unknown>;
}

function keep(key: string, value: unknown): void {
  history.replaceState({ ...kept(), [key]: value }, '');
}

/** useState whose value the shown history entry keeps; a new entry starts from initial. */
export function useEntryState<T>(key: string, initial: T): [T, (next: T) => void] {
  const [value, setValue] = useState<T>(() => (key in kept() ? kept()[key] as T : initial));
  return [value, (next) => {
    setValue(next);
    keep(key, next);
  }];
}

/** Opens another screen from its top; going back returns to where this one was scrolled (useScrollReturn). */
export function openScreen(hash: string): void {
  if (location.hash === hash) return;
  keep(SCROLL, window.scrollY);
  pushHash(hash);
  window.scrollTo({ top: 0 });
}

/** How long a screen returned to may keep loading what the kept scroll position needs. */
const LOADING_MS = 5000;

/**
 * Scrolls back to where openScreen left the entry now shown. The browser's own restoration runs before the
 * screen has read its data and is as tall as it was, so this follows the page while it grows, until the
 * owner takes over.
 */
export function useScrollReturn(hash: string): void {
  useEffect(() => {
    void hash;
    const top = kept()[SCROLL];
    if (typeof top !== 'number') return;
    // Taken once: a later visit of the entry (a reload, forward) is the browser's to restore.
    keep(SCROLL, undefined);
    const reveal = () => window.scrollTo({ top });
    reveal();
    const growing = new ResizeObserver(reveal);
    growing.observe(document.body);
    const stop = () => growing.disconnect();
    const timer = setTimeout(stop, LOADING_MS);
    const owner = { once: true, passive: true } as const;
    const inputs = ['wheel', 'touchstart', 'pointerdown', 'keydown'];
    for (const type of inputs) addEventListener(type, stop, owner);
    return () => {
      stop();
      clearTimeout(timer);
      for (const type of inputs) removeEventListener(type, stop);
    };
  }, [hash]);
}
