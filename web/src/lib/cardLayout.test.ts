import { afterEach, describe, expect, it, vi } from 'vitest';
import { arrangeUnits, cardPrefsStore, moveUnit, NO_CARD_PREFS, parseCardPrefs, rowSpans, stepUnit, withMember } from './cardLayout.ts';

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
    // Prefs saved before phones folded cards by default have no `expanded` list.
    expect(parseCardPrefs({ order: ['a'], hidden: [], collapsed: ['b'] })).toEqual({ order: ['a'], hidden: [], collapsed: ['b'], expanded: [] });
    expect(parseCardPrefs({ order: [], hidden: [], collapsed: [], expanded: ['c'] })).toEqual({ order: [], hidden: [], collapsed: [], expanded: ['c'] });
    expect(parseCardPrefs({ order: [], hidden: [], collapsed: [], expanded: 'c' })).toBeUndefined();
    expect(parseCardPrefs({ order: ['a'], hidden: [1], collapsed: [] })).toBeUndefined();
    expect(parseCardPrefs(['a'])).toBeUndefined();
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
