// What the owner changed about a page's cards on this device: their order, which are hidden (or shown,
// for a card the page hides by default) and which are folded to their title row (or opened, for a card
// the page folds by default). layoutConfig.ts stays the default; "카드 배치 초기화" drops these and goes
// back to it.
import { isRecord } from './guards.ts';
import type { GridPage, GridPageId } from './layoutConfig.ts';
import { defineStore, renameStoredValue, type Store } from './store.ts';

export interface CardPrefs {
  /** Cards in the reading order the owner put them; cards not listed keep their config place. */
  order: readonly string[];
  hidden: readonly string[];
  collapsed: readonly string[];
  /** Cards opened that the page folds by default. */
  expanded: readonly string[];
  /** Cards shown that the page hides by default. */
  shown: readonly string[];
}

export const NO_CARD_PREFS: CardPrefs = { order: [], hidden: [], collapsed: [], expanded: [], shown: [] };

const PREFIX = 'stocks:cards:';

function isStringList(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((item) => typeof item === 'string');
}

/** Saved prefs; `expanded` and `shown` came later and are empty when missing. */
export function parseCardPrefs(raw: unknown): CardPrefs | undefined {
  if (!isRecord(raw)) return undefined;
  const { order, hidden, collapsed, expanded = [], shown = [] } = raw;
  if (!isStringList(order) || !isStringList(hidden) || !isStringList(collapsed) || !isStringList(expanded) || !isStringList(shown)) {
    return undefined;
  }
  return { order, hidden, collapsed, expanded, shown };
}

/**
 * Pages whose prefs were saved under another id, moved over the first time the page is read. The home's
 * market weather and morning summary were its right column before the watchlist rail took that place.
 */
const FORMER_IDS: Partial<Record<GridPageId, string>> = { stocksHomeLead: 'stocksHomeAside' };

const stores = new Map<GridPageId, Store<CardPrefs>>();

/** The saved preferences of one page; one store per page, kept in localStorage. */
export function cardPrefsStore(page: GridPageId): Store<CardPrefs> {
  let store = stores.get(page);
  if (store === undefined) {
    const former = FORMER_IDS[page];
    if (former !== undefined) renameStoredValue(`${PREFIX}${former}`, `${PREFIX}${page}`);
    store = defineStore(`${PREFIX}${page}`, NO_CARD_PREFS, parseCardPrefs);
    stores.set(page, store);
  }
  return store;
}

/** True when prefs differ from the page's default layout. */
export function isCustomized(prefs: CardPrefs): boolean {
  return prefs.order.length > 0 || prefs.hidden.length > 0 || prefs.collapsed.length > 0 || prefs.expanded.length > 0 ||
    prefs.shown.length > 0;
}

/** list with id in it when `on`, without it otherwise. */
export function withMember(list: readonly string[], id: string, on: boolean): readonly string[] {
  const has = list.includes(id);
  if (has === on) return list;
  return on ? [...list, id] : list.filter((item) => item !== id);
}

/** What a page starts with before the owner changes anything: the cards it folds and the ones it hides. */
export interface CardDefaults {
  folded: ReadonlySet<string>;
  hidden: ReadonlySet<string>;
}

/** A page's defaults on this screen: `folded` and `hidden` and, on phones, `foldOnPhone` and `hideOnPhone`. */
export function cardDefaults(config: GridPage<string>, phone: boolean): CardDefaults {
  return {
    folded: new Set([...(config.folded ?? []), ...(phone ? config.foldOnPhone ?? [] : [])]),
    hidden: new Set([...(config.hidden ?? []), ...(phone ? config.hideOnPhone ?? [] : [])]),
  };
}

export function isHidden(prefs: CardPrefs, defaults: CardDefaults, card: string): boolean {
  return prefs.hidden.includes(card) || (defaults.hidden.has(card) && !prefs.shown.includes(card));
}

/** prefs with card hidden or shown; a card hidden by default remembers being shown, any other being hidden. */
export function withHidden(prefs: CardPrefs, defaults: CardDefaults, card: string, on: boolean): CardPrefs {
  const byDefault = defaults.hidden.has(card);
  return { ...prefs, hidden: withMember(prefs.hidden, card, on && !byDefault), shown: withMember(prefs.shown, card, !on && byDefault) };
}

export function isFolded(prefs: CardPrefs, defaults: CardDefaults, card: string): boolean {
  return prefs.collapsed.includes(card) || (defaults.folded.has(card) && !prefs.expanded.includes(card));
}

/** prefs with card folded or opened; a card folded by default remembers being opened, any other being folded. */
export function withFolded(prefs: CardPrefs, defaults: CardDefaults, card: string, on: boolean): CardPrefs {
  const byDefault = defaults.folded.has(card);
  return {
    ...prefs,
    collapsed: withMember(prefs.collapsed, card, on && !byDefault),
    expanded: withMember(prefs.expanded, card, !on && byDefault),
  };
}

/**
 * A column's units in the saved order. Units the saved order does not know (new cards) go back to
 * their index in the config; saved ids no longer in the column are ignored.
 */
export function arrangeUnits(config: readonly string[], order: readonly string[]): string[] {
  const known = new Set(config);
  const arranged = order.filter((id) => known.has(id));
  const placed = new Set(arranged);
  config.forEach((id, index) => {
    if (!placed.has(id)) arranged.splice(Math.min(index, arranged.length), 0, id);
  });
  return arranged;
}

export type DropPlace = 'before' | 'after';

/**
 * The saved order after moving `id` next to `target` in `column` (the column's arranged units).
 * Other columns' saved entries are kept.
 */
export function moveUnit(order: readonly string[], column: readonly string[], id: string, target: string, place: DropPlace): readonly string[] {
  if (id === target || !column.includes(id) || !column.includes(target)) return order;
  const next = column.filter((unit) => unit !== id);
  next.splice(next.indexOf(target) + (place === 'after' ? 1 : 0), 0, id);
  if (next.every((unit, index) => unit === column[index])) return order;
  const inColumn = new Set(column);
  return [...order.filter((unit) => !inColumn.has(unit)), ...next];
}

/**
 * The saved order after moving `id` one place up (-1) or down (1) past its visible neighbour; the
 * order unchanged at either end.
 */
export function stepUnit(order: readonly string[], column: readonly string[], visible: readonly string[], id: string, step: -1 | 1): readonly string[] {
  const target = visible[visible.indexOf(id) + step];
  if (target === undefined || !visible.includes(id)) return order;
  return moveUnit(order, column, id, target, step < 0 ? 'before' : 'after');
}

/**
 * Column spans of a row's places (config sizes) once some have no card to show: those give their
 * columns to the shown places in proportion to their sizes, the last shown place taking what
 * rounding leaves. Null for a place not shown.
 */
export function rowSpans(sizes: readonly number[], shown: readonly boolean[]): (number | null)[] {
  const total = sizes.reduce((sum, size) => sum + size, 0);
  const kept = sizes.reduce((sum, size, index) => sum + (shown[index] ? size : 0), 0);
  if (kept === 0) return sizes.map(() => null);
  const spans: (number | null)[] = sizes.map((size, index) => (shown[index] ? Math.round(size * total / kept) : null));
  const last = shown.lastIndexOf(true);
  spans[last] = total - spans.reduce<number>((sum, span, index) => sum + (index === last ? 0 : span ?? 0), 0);
  return spans;
}
