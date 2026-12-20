import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  arrangeUnits, cardDefaults, cardPrefsStore, isFolded, isHidden, moveUnit, NO_CARD_PREFS, parseCardPrefs, rowSpans, stepUnit,
  withFolded, withHidden, withMember,
} from './cardLayout.ts';

afterEach(() => vi.unstubAllGlobals());

describe('card order', () => {
  it('keeps the config order until the owner moves something', () => {
    expect(arrangeUnits(['a', 'b', 'c'], [])).toEqual(['a', 'b', 'c']);
  });

  it('follows the saved order and slots a new card in at its config place', () => {
    expect(arrangeUnits(['a', 'b', 'new', 'c'], ['c', 'a', 'b', 'gone'])).toEqual(['c', 'a', 'new', 'b']);
  });

  it('moves a card before or after another in its column and keeps the other columns', () => {
    const order = ['x', 'y'];
    expect(moveUnit(order, ['a', 'b', 'c'], 'c', 'a', 'before')).toEqual(['x', 'y', 'c', 'a', 'b']);
    expect(moveUnit(order, ['a', 'b', 'c'], 'a', 'b', 'after')).toEqual(['x', 'y', 'b', 'a', 'c']);
  });

  it('leaves the order alone for a drop that changes nothing or leaves the column', () => {
    const order: string[] = [];
    expect(moveUnit(order, ['a', 'b'], 'a', 'b', 'before')).toBe(order);
    expect(moveUnit(order, ['a', 'b'], 'a', 'a', 'after')).toBe(order);
    expect(moveUnit(order, ['a', 'b'], 'a', 'z', 'after')).toBe(order);
  });

  it('steps past the next visible card and stops at the ends', () => {
    const column = ['a', 'hidden', 'b', 'c'];
    const visible = ['a', 'b', 'c'];
    expect(stepUnit([], column, visible, 'a', 1)).toEqual(['hidden', 'b', 'a', 'c']);
    expect(stepUnit([], column, visible, 'c', -1)).toEqual(['a', 'hidden', 'c', 'b']);
    expect(stepUnit([], column, visible, 'a', -1)).toEqual([]);
    expect(stepUnit([], column, visible, 'c', 1)).toEqual([]);
  });
});

describe('card preferences', () => {
  it('adds and removes a card from a list once', () => {
    const list = ['a'];
    expect(withMember(list, 'a', true)).toBe(list);
    expect(withMember(list, 'b', true)).toEqual(['a', 'b']);
    expect(withMember(list, 'a', false)).toEqual([]);
  });

  it('drops stored preferences of the wrong shape', () => {
    // Prefs saved before phones folded cards by default have no `expanded` list, and none before
    // pages hid cards by default a `shown` one.
    expect(parseCardPrefs({ order: ['a'], hidden: [], collapsed: ['b'] })).toEqual({ order: ['a'], hidden: [], collapsed: ['b'], expanded: [], shown: [] });
    expect(parseCardPrefs({ order: [], hidden: [], collapsed: [], expanded: ['c'] })).toEqual({ order: [], hidden: [], collapsed: [], expanded: ['c'], shown: [] });
    expect(parseCardPrefs({ order: [], hidden: [], collapsed: [], expanded: [], shown: ['d'] })?.shown).toEqual(['d']);
    expect(parseCardPrefs({ order: [], hidden: [], collapsed: [], expanded: 'c' })).toBeUndefined();
    expect(parseCardPrefs({ order: [], hidden: [], collapsed: [], shown: [1] })).toBeUndefined();
    expect(parseCardPrefs({ order: ['a'], hidden: [1], collapsed: [] })).toBeUndefined();
    expect(parseCardPrefs(['a'])).toBeUndefined();
  });

  it('starts cards hidden or folded as the page says until the owner changes them', () => {
    const page = { rows: [], folded: ['f'], foldOnPhone: ['p'], hidden: ['h'], hideOnPhone: ['q'] };
    const wide = cardDefaults(page, false);
    const phone = cardDefaults(page, true);
    expect(isHidden(NO_CARD_PREFS, wide, 'h')).toBe(true);
    expect(isHidden(NO_CARD_PREFS, wide, 'f')).toBe(false);
    expect([isHidden(NO_CARD_PREFS, wide, 'q'), isHidden(NO_CARD_PREFS, phone, 'q'), isHidden(NO_CARD_PREFS, phone, 'h')]).toEqual([false, true, true]);
    expect([isFolded(NO_CARD_PREFS, wide, 'f'), isFolded(NO_CARD_PREFS, wide, 'p'), isFolded(NO_CARD_PREFS, phone, 'p')]).toEqual([true, false, true]);

    // Showing a card hidden by default is what gets saved; hiding it again goes back to the default.
    const shown = withHidden(NO_CARD_PREFS, wide, 'h', false);
    expect(shown).toMatchObject({ hidden: [], shown: ['h'] });
    expect(isHidden(shown, wide, 'h')).toBe(false);
    expect(withHidden(shown, wide, 'h', true)).toMatchObject({ hidden: [], shown: [] });
    // Any other card saves being hidden.
    expect(withHidden(NO_CARD_PREFS, wide, 'f', true)).toMatchObject({ hidden: ['f'], shown: [] });

    const opened = withFolded(NO_CARD_PREFS, wide, 'f', false);
    expect(opened).toMatchObject({ collapsed: [], expanded: ['f'] });
    expect(isFolded(opened, wide, 'f')).toBe(false);
    expect(withFolded(opened, wide, 'f', true)).toMatchObject({ collapsed: [], expanded: [] });
    expect(withFolded(NO_CARD_PREFS, wide, 'x', true)).toMatchObject({ collapsed: ['x'], expanded: [] });
  });

  it('keeps each page in its own key on this device', () => {
    const saved = new Map<string, string>();
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => saved.get(key) ?? null,
      setItem: (key: string, value: string) => { saved.set(key, value); },
    });
    const home = cardPrefsStore('stocksToday');
    expect(home.get()).toBe(NO_CARD_PREFS);
    home.set({ ...NO_CARD_PREFS, hidden: ['heatmap'] });
    expect(cardPrefsStore('stocksToday').get().hidden).toEqual(['heatmap']);
    expect(cardPrefsStore('stockOverview').get()).toBe(NO_CARD_PREFS);
    expect([...saved.keys()]).toEqual(['stocks:cards:stocksToday']);
  });

  it('carries what was saved for the home right column over to the cards that moved to the lead', () => {
    const saved = new Map<string, string>([
      ['stocks:cards:stocksHomeAside', JSON.stringify({ order: ['morning', 'weather'], hidden: ['morning'], collapsed: ['weather'] })],
    ]);
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => saved.get(key) ?? null,
      setItem: (key: string, value: string) => { saved.set(key, value); },
      removeItem: (key: string) => { saved.delete(key); },
    });
    const lead = cardPrefsStore('stocksHomeLead').get();
    const defaults = cardDefaults({ rows: [] }, false);
    expect([isHidden(lead, defaults, 'morning'), isFolded(lead, defaults, 'weather')]).toEqual([true, true]);
    expect([...saved.keys()]).toEqual(['stocks:cards:stocksHomeLead']);
  });
});

describe('row spans', () => {
  it('keeps the config sizes while every place shows a card', () => {
    expect(rowSpans([8, 4], [true, true])).toEqual([8, 4]);
    expect(rowSpans([6], [true])).toEqual([6]);
  });

  it('gives the columns of a missing place to the others in proportion', () => {
    expect(rowSpans([8, 4], [true, false])).toEqual([12, null]);
    expect(rowSpans([4, 4, 4], [true, false, true])).toEqual([6, null, 6]);
    expect(rowSpans([6, 4], [false, true])).toEqual([null, 10]);
  });

  it('shows nothing for a row without cards', () => {
    expect(rowSpans([8, 4], [false, false])).toEqual([null, null]);
  });
});
