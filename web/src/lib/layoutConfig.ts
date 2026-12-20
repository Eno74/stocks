// Where every card sits: which cards each page shows, in what order and size.
// Moving, resizing or removing a card is an edit to this file only.

/**
 * Card widths on the 12-column grid: S 4 columns, M 6, L 8, F the full 12. The grid has 12 columns on
 * screens 900px and wider once the page's column is 600px wide; in a narrower column (the right column,
 * phones) every card takes the full width, in reading order.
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
  /** Cards that start hidden on phones (640px and narrower). */
  hideOnPhone?: readonly K[];
}

/**
 * Cards each page can place. The page's module renders every key listed here
 * (TypeScript checks it); the layouts below decide where they go.
 *
 * The home tab is four pages: the lead at the top of the main column, its two sections under it, 오늘 (what
 * changes during the session) and 분석 (what is recomputed after the close), and the watchlist rail on the
 * right. The stock tab is the chart over the sub-tabs, one page per sub-tab, and its right column.
 */
export const PAGE_CARDS = {
  stocksHomeLead: ['morning', 'weather'],
  stocksHomeRail: ['watchlist', 'filings'],
  stocksToday: ['heatmap', 'near', 'upcoming', 'news', 'alerts'],
  stocksAnalysis: ['scorecard', 'institutions', 'correlation', 'returns', 'backtest', 'sentiment', 'theses', 'ranking', 'economy'],
  stockChart: ['chart'],
  stockAside: ['trades', 'quote', 'plans', 'holders'],
  stockOverview: ['grade', 'range', 'events'],
  stockEarnings: ['reaction', 'surprise', 'events'],
  stockValue: ['valuation', 'reports', 'summary', 'financials'],
  stockFlows: ['flow', 'insiders', 'institutions', 'options', 'foreign', 'lending'],
  stockFilings: ['disclosures', 'digest', 'news'],
  stocksSchedule: ['schedule'],
} as const satisfies Record<string, readonly string[]>;

export type GridPageId = keyof typeof PAGE_CARDS;
export type CardKey<P extends GridPageId> = (typeof PAGE_CARDS)[P][number];

export const GRID_PAGES: { readonly [P in GridPageId]: GridPage<CardKey<P>> } = {
  // The top of the main column: the morning summary beside the market weather (the major indices, the
  // won-dollar rate, VIX and the sessions). In a column narrower than 600px the weather follows the summary.
  stocksHomeLead: {
    rows: [[{ card: 'morning', size: 'L' }, { card: 'weather', size: 'S' }]],
  },
  // The right column: the watchlist rail over the week's new filings and reports. Below 900px the rail is
  // the drawer the top bar's list button opens and the filings follow 오늘 in the main column.
  stocksHomeRail: { rows: [[{ card: 'watchlist', size: 'F' }], [{ card: 'filings', size: 'F' }]] },
  // The treemap beside the theses near target, the week strip across, then news beside the alerts.
  stocksToday: {
    rows: [
      [{ card: 'heatmap', size: 'L' }, { card: 'near', size: 'S' }],
      [{ card: 'upcoming', size: 'F' }],
      [{ card: 'news', size: 'M' }, { card: 'alerts', size: 'M' }],
    ],
    foldOnPhone: ['upcoming', 'news'],
  },
  // One ledger: every analysis card starts folded to a row with its key figure and opens full width.
  stocksAnalysis: {
    rows: [
      [{ card: 'scorecard', size: 'F' }],
      [{ card: 'institutions', size: 'F' }],
      [{ card: 'correlation', size: 'F' }],
      [{ card: 'returns', size: 'F' }],
      [{ card: 'backtest', size: 'F' }],
      [{ card: 'sentiment', size: 'F' }],
      [{ card: 'theses', size: 'F' }],
      // Hidden until the owner shows them: the ranking with the watchlist editor, and ECOS.
      [{ card: 'ranking', size: 'F' }],
      [{ card: 'economy', size: 'F' }],
    ],
    folded: ['scorecard', 'institutions', 'correlation', 'returns', 'backtest', 'sentiment', 'theses', 'ranking', 'economy'],
    hidden: ['ranking', 'economy'],
  },
  // The chart sits over the sub-tabs, so every sub-tab shows it.
  stockChart: { rows: [[{ card: 'chart', size: 'F' }]] },
  // The right column: live trades, today's range, the symbol's theses and alerts, then who holds and trades it.
  // Below 900px these follow the sub-tab's cards; phones show today's range in the stock header instead.
  stockAside: {
    rows: [[{ card: 'trades', size: 'F' }], [{ card: 'quote', size: 'F' }], [{ card: 'plans', size: 'F' }], [{ card: 'holders', size: 'F' }]],
    hideOnPhone: ['quote'],
  },
  stockOverview: {
    rows: [
      [{ card: 'grade', size: 'M' }, { card: 'range', size: 'M' }],
      [{ card: 'events', size: 'M' }],
    ],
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
