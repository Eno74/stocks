import { useSyncExternalStore } from 'react';
import { defineStore, removeStoredValues } from './store.ts';

// The page follows the system's light or dark setting (styles/tokens.css) until the owner picks the
// other one on this device; picking the system's own again goes back to following it.

export type Theme = 'light' | 'dark';

const themeStore = defineStore<Theme | null>('stocks:theme', null, (raw) => (raw === 'light' || raw === 'dark' ? raw : undefined));

const SYSTEM_DARK = '(prefers-color-scheme: dark)';

/** The theme on screen: the one picked on this device, else the system's. */
export function shownTheme(): Theme {
  return themeStore.get() ?? (matchMedia(SYSTEM_DARK).matches ? 'dark' : 'light');
}

function subscribe(listener: () => void): () => void {
  const query = matchMedia(SYSTEM_DARK);
  query.addEventListener('change', listener);
  const unsubscribe = themeStore.subscribe(listener);
  return () => {
    query.removeEventListener('change', listener);
    unsubscribe();
  };
}

export function useTheme(): Theme {
  return useSyncExternalStore(subscribe, shownTheme, () => 'light');
}

/** Shows the other theme. Landing on the system's own forgets the pick, so the page follows the system again. */
export function toggleTheme(): void {
  const next: Theme = shownTheme() === 'dark' ? 'light' : 'dark';
  const system: Theme = matchMedia(SYSTEM_DARK).matches ? 'dark' : 'light';
  if (next === system) removeStoredValues((key) => key === themeStore.key);
  else themeStore.set(next);
}

/** Puts the picked theme on the page (`data-theme` on the root, styles/tokens.css) now and on every change; returns a stop function. */
export function watchTheme(): () => void {
  const apply = () => {
    const theme = themeStore.get();
    if (theme === null) delete document.documentElement.dataset.theme;
    else document.documentElement.dataset.theme = theme;
  };
  apply();
  return themeStore.subscribe(apply);
}
