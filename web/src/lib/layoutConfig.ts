// Where every card sits: which cards each page shows, in what order and size.
// Moving, resizing or removing a card is an edit to this file only.

/**
 * Card widths on the 12-column grid: S 4 columns, M 6, L 8, F the full 12. Below 1000px every card
 * takes the full width of the one column the page stacks into, in reading order.
 */
export type CardSize = 'S' | 'M' | 'L' | 'F';

export const SIZE_SPAN: Readonly<Record<CardSize, number>> = { S: 4, M: 6, L: 8, F: 12 };

/** One card `size` wide. */
export interface CardSlot<K extends string> {
  card: K;
  size: CardSize;
}

/** Cards on top of each other in one `size`-wide slot; the last one grows to the height of the row. */
export interface StackSlot<K extends string> {
  stack: readonly K[];
  size: CardSize;
}

export type Slot<K extends string> = CardSlot<K> | StackSlot<K>;

/**
 * Slots side by side, at most 12 columns together; the slots of a row grow to the same height.
 * When a slot has no card to show (hidden, or one the page renders as null because it does not
 * apply), the other slots of the row share its width.
 */
export type Row<K extends string> = readonly Slot<K>[];

export interface GridPage<K extends string> {
  rows: readonly Row<K>[];
  /** Cards that start folded to their title row on every screen. */
  folded?: readonly K[];
  /** Cards that start folded to their title row on phones (640px and narrower). */
  foldOnPhone?: readonly K[];
  /** Cards that start hidden, waiting in the hidden-cards row until the owner shows them. */
  hidden?: readonly K[];
}

/**
 * Cards each page can place. The page's module renders every key listed here
 * (TypeScript checks it); the layouts below decide where they go.
 *
 * The home tab is three pages: the cards above its sections, then 오늘 (what changes during the
 * session) and 분석 (what is recomputed after the close). The stock tab is one page per sub-tab.
 */
export const PAGE_CARDS = {
  stocksHomeTop: ['weather'],
  stocksToday: ['heatmap', 'morning', 'alerts', 'near', 'upcoming', 'news'],
  stocksAnalysis: ['scorecard', 'correlation', 'institutions', 'returns', 'backtest', 'sentiment', 'theses', 'ranking', 'economy'],
  stockOverview: ['chart', 'grade', 'range', 'theses', 'alerts'],
  stockEarnings: ['reaction', 'surprise', 'events'],
  stockValue: ['valuation', 'reports', 'summary', 'financials'],
  stockFlows: ['flow', 'insiders', 'institutions', 'options', 'foreign', 'lending'],
  stockFilings: ['disclosures', 'digest', 'news'],
  stocksSchedule: ['schedule'],
} as const satisfies Record<string, readonly string[]>;

export type GridPageId = keyof typeof PAGE_CARDS;
export type CardKey<P extends GridPageId> = (typeof PAGE_CARDS)[P][number];

export const GRID_PAGES: { readonly [P in GridPageId]: GridPage<CardKey<P>> } = {
  // Market weather carries the major indices and the won-dollar rate.
  stocksHomeTop: { rows: [[{ card: 'weather', size: 'F' }]] },
  stocksToday: {
    rows: [
      [{ card: 'heatmap', size: 'L' }, { stack: ['morning', 'alerts'], size: 'S' }],
      [{ card: 'near', size: 'S' }, { card: 'upcoming', size: 'S' }, { card: 'news', size: 'S' }],
    ],
    foldOnPhone: ['upcoming', 'news'],
  },
  stocksAnalysis: {
    rows: [
      [{ card: 'scorecard', size: 'L' }, { card: 'correlation', size: 'S' }],
      [{ card: 'institutions', size: 'M' }, { card: 'returns', size: 'M' }],
      [{ card: 'backtest', size: 'M' }, { card: 'sentiment', size: 'M' }],
      // Not in the design: the thesis list (folded), the ranking with the watchlist editor and ECOS (hidden).
      [{ card: 'theses', size: 'F' }],
      [{ card: 'ranking', size: 'M' }, { card: 'economy', size: 'M' }],
    ],
    folded: ['backtest', 'sentiment', 'theses'],
    foldOnPhone: ['scorecard', 'correlation', 'institutions', 'returns', 'backtest', 'sentiment', 'theses', 'ranking', 'economy'],
    hidden: ['ranking', 'economy'],
  },
  stockOverview: {
    rows: [
      [{ card: 'chart', size: 'L' }, { stack: ['grade', 'range'], size: 'S' }],
      [{ card: 'theses', size: 'L' }, { card: 'alerts', size: 'S' }],
    ],
    foldOnPhone: ['alerts'],
  },
  stockEarnings: {
    rows: [[{ card: 'reaction', size: 'L' }, { stack: ['surprise', 'events'], size: 'S' }]],
  },
  stockValue: {
    rows: [
      [{ card: 'valuation', size: 'L' }, { stack: ['reports', 'summary'], size: 'S' }],
      [{ card: 'financials', size: 'F' }],
    ],
  },
  stockFlows: {
    rows: [
      [{ card: 'flow', size: 'M' }, { card: 'insiders', size: 'M' }],
      // US symbols: 13F holders and options. A Korean symbol has neither, so this row goes away and the
      // foreign ownership and lending row below (domestic only) takes its place.
      [{ card: 'institutions', size: 'M' }, { card: 'options', size: 'M' }],
      [{ card: 'foreign', size: 'M' }, { card: 'lending', size: 'M' }],
    ],
  },
  stockFilings: {
    rows: [
      [{ card: 'disclosures', size: 'L' }, { card: 'digest', size: 'S' }],
      [{ card: 'news', size: 'F' }],
    ],
  },
  stocksSchedule: { rows: [[{ card: 'schedule', size: 'F' }]] },
};
