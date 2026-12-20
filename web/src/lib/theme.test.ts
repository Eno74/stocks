import { afterEach, expect, it, vi } from 'vitest';
import { shownTheme, toggleTheme } from './theme.ts';

function stubDevice(systemDark: boolean): Map<string, string> {
  const saved = new Map<string, string>();
  vi.stubGlobal('localStorage', {
    get length() { return saved.size; },
    key: (index: number) => [...saved.keys()][index] ?? null,
    getItem: (key: string) => saved.get(key) ?? null,
    setItem: (key: string, value: string) => { saved.set(key, value); },
    removeItem: (key: string) => { saved.delete(key); },
  });
  vi.stubGlobal('matchMedia', () => ({ matches: systemDark }));
  return saved;
}

afterEach(() => {
  vi.unstubAllGlobals();
});

it('keeps the other theme on this device and forgets it on the way back', () => {
  const saved = stubDevice(false);
  expect(shownTheme()).toBe('light');
  toggleTheme();
  expect(shownTheme()).toBe('dark');
  expect([...saved.keys()]).toEqual(['stocks:theme']);
  // Back on the system's own theme the page follows the system again.
  toggleTheme();
  expect(shownTheme()).toBe('light');
  expect(saved.size).toBe(0);
});

it('starts from a dark system', () => {
  const saved = stubDevice(true);
  expect(shownTheme()).toBe('dark');
  toggleTheme();
  expect(shownTheme()).toBe('light');
  expect(saved.get('stocks:theme')).toBe('"light"');
});
