import { afterEach, describe, expect, it, vi } from 'vitest';
import { arrangeUnits, cardPrefsStore, moveUnit, NO_CARD_PREFS, parseCardPrefs, stepUnit, withMember } from './cardLayout.ts';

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
    expect(parseCardPrefs({ order: ['a'], hidden: [], collapsed: ['b'] })).toEqual({ order: ['a'], hidden: [], collapsed: ['b'] });
    expect(parseCardPrefs({ order: ['a'], hidden: [1], collapsed: [] })).toBeUndefined();
    expect(parseCardPrefs(['a'])).toBeUndefined();
  });

  it('keeps each page in its own key on this device', () => {
    const saved = new Map<string, string>();
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => saved.get(key) ?? null,
      setItem: (key: string, value: string) => { saved.set(key, value); },
    });
    const home = cardPrefsStore('stocksHome');
    expect(home.get()).toBe(NO_CARD_PREFS);
    home.set({ ...NO_CARD_PREFS, hidden: ['heatmap'] });
    expect(cardPrefsStore('stocksHome').get().hidden).toEqual(['heatmap']);
    expect(cardPrefsStore('stocksDetail').get()).toBe(NO_CARD_PREFS);
    expect([...saved.keys()]).toEqual(['stocks:cards:stocksHome']);
  });
});
