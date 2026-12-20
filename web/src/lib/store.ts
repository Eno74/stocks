// A value kept in localStorage that React can subscribe to. Reads go to
// localStorage every time (with the parsed result memoized per raw string), so
// a write from another tab shows up through the `storage` event.
//
// A write that localStorage rejects (quota, private mode) is not lost for the
// running page: the value stays in memory and set() reports false so the caller
// can tell the user it was not saved to this browser.

type Listener = () => void;

export interface Store<T> {
  readonly key: string;
  get(): T;
  /** Updates the value and notifies subscribers. Returns false when localStorage did not keep it. */
  set(value: T): boolean;
  subscribe(listener: Listener): () => void;
}

const listenersByKey = new Map<string, Set<Listener>>();
const resetsByKey = new Map<string, Set<(removed: boolean) => void>>();
let storageEventAttached = false;

function attachStorageEvent(): void {
  if (storageEventAttached || typeof addEventListener !== 'function') return;
  storageEventAttached = true;
  addEventListener('storage', (event) => {
    // key is null when the whole storage was cleared.
    const keys = event.key === null ? [...listenersByKey.keys()] : [event.key];
    for (const key of keys) {
      for (const listener of listenersByKey.get(key) ?? []) listener();
    }
  });
}

function storage(): Storage | null {
  try {
    return globalThis.localStorage ?? null;
  } catch {
    return null;
  }
}

/** Removes persisted values and resets matching stores, even when storage is unavailable. */
export function removeStoredValues(match: (key: string) => boolean): void {
  const area = storage();
  const keys = new Set([...resetsByKey.keys()].filter(match));
  try {
    if (area !== null) {
      for (let index = 0; index < area.length; index += 1) {
        const key = area.key(index);
        if (key !== null && match(key)) keys.add(key);
      }
    }
  } catch {
    // Known stores still reset when enumerating storage is denied.
  }
  for (const key of keys) {
    let removed = false;
    try {
      if (area !== null) {
        area.removeItem(key);
        removed = area.getItem(key) === null;
      }
    } catch {
      // Hide an undeletable persisted value in this tab.
    }
    for (const reset of resetsByKey.get(key) ?? []) reset(removed);
  }
}

/**
 * Moves a value saved under `from` to `to`, unless `to` already holds one; `from` is removed either way.
 * Nothing happens when `from` is empty or storage is denied (the new key then starts from its fallback).
 */
export function renameStoredValue(from: string, to: string): void {
  const area = storage();
  if (area === null) return;
  try {
    const raw = area.getItem(from);
    if (raw === null) return;
    if (area.getItem(to) === null) area.setItem(to, raw);
    area.removeItem(from);
  } catch {
    // Denied storage keeps the old key; the page shows its defaults.
  }
}

/**
 * parse turns the stored JSON into a T, or returns undefined when the stored
 * value is not usable; the fallback is used then. fallback must be a constant
 * so repeated reads return the same object.
 */
export function defineStore<T>(key: string, fallback: T, parse: (raw: unknown) => T | undefined): Store<T> {
  let lastRaw: string | null = null;
  let lastValue: T = fallback;
  // Set only while localStorage refuses writes.
  let memoryOnly: { value: T } | null = null;

  const listeners = new Set<Listener>();
  listenersByKey.set(key, listeners);
  const resets = resetsByKey.get(key) ?? new Set<(removed: boolean) => void>();
  resets.add((removed) => {
    lastRaw = null;
    lastValue = fallback;
    memoryOnly = removed ? null : { value: fallback };
    for (const listener of listeners) listener();
  });
  resetsByKey.set(key, resets);

  return {
    key,
    get() {
      if (memoryOnly !== null) return memoryOnly.value;
      let raw: string | null = null;
      try {
        raw = storage()?.getItem(key) ?? null;
      } catch {
        raw = null;
      }
      if (raw === lastRaw) return lastValue;
      lastRaw = raw;
      lastValue = fallback;
      if (raw !== null) {
        try {
          lastValue = parse(JSON.parse(raw)) ?? fallback;
        } catch {
          lastValue = fallback;
        }
      }
      return lastValue;
    },
    set(value) {
      let persisted = true;
      try {
        const area = storage();
        if (area === null) throw new Error('no localStorage');
        area.setItem(key, JSON.stringify(value));
        memoryOnly = null;
      } catch {
        persisted = false;
        memoryOnly = { value };
      }
      for (const listener of listeners) listener();
      return persisted;
    },
    subscribe(listener) {
      attachStorageEvent();
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}
