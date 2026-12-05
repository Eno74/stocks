// Where every card sits: which cards each tab shows, in what order and size.
// Moving, resizing or removing a card is an edit to this file only.

/**
 * A card the page renders under this key. `order` is the position once the
 * page stacks into one column (below 1000px); without it the slot keeps its
 * place in reading order.
 */
export type CardSlot<K extends string> = K | { card: K; order?: number };

/** Slots side by side in equal widths (one column on narrow screens). */
export interface RowSlot<K extends string> {
  row: readonly CardSlot<K>[];
}

export type Slot<K extends string> = CardSlot<K> | RowSlot<K>;

/** A stack of slots `span` columns wide out of 12. Columns fill the grid left to right, wrapping like text. */
export interface Column<K extends string> {
  span: number;
  slots: readonly Slot<K>[];
}

export interface GridPage<K extends string> {
  columns: readonly Column<K>[];
}

/**
 * Cards each tab can place. The tab's module renders every key listed here
 * (TypeScript checks it); the layouts below decide where they go.
 */
export const PAGE_CARDS = {
  stocksHome: ['weather', 'indices', 'ranking', 'heatmap', 'returns', 'correlation', 'institutions', 'theses', 'scorecard', 'backtest', 'economy', 'upcoming', 'alerts', 'news', 'sentiment'],
  stocksDetail: ['weather', 'quote', 'chart', 'theses', 'alerts', 'disclosures', 'reaction', 'surprise', 'digest', 'insiders', 'flow', 'reports', 'valuation', 'grade', 'range', 'options', 'events', 'news'],
  stocksSchedule: ['schedule'],
} as const satisfies Record<string, readonly string[]>;

export type GridPageId = keyof typeof PAGE_CARDS;
export type CardKey<P extends GridPageId> = (typeof PAGE_CARDS)[P][number];

export const GRID_PAGES: { readonly [P in GridPageId]: GridPage<CardKey<P>> } = {
  stocksHome: {
    columns: [
      { span: 12, slots: ['weather', 'indices'] },
      { span: 9, slots: ['ranking', 'heatmap', 'returns', 'correlation', 'institutions', 'theses', 'scorecard', 'backtest'] },
      { span: 3, slots: ['economy', 'upcoming', 'alerts', 'news', 'sentiment'] },
    ],
  },
  stocksDetail: {
    columns: [
      { span: 12, slots: [{ card: 'weather', order: 2 }] },
      {
        span: 9,
        slots: [
          { card: 'quote', order: 1 },
          { card: 'chart', order: 3 },
          // Under the chart it marks; on one column after the AI summary, before the reaction card.
          { card: 'disclosures', order: 15 },
          // The price moves after the releases the timeline lists, next to how far the results beat
          // the estimates; right after it on one column.
          {
            row: [
              { card: 'reaction', order: 16 },
              { card: 'surprise', order: 17 },
            ],
          },
          // Who inside the company traded, after the filings that report it; last on one column.
          { card: 'insiders', order: 18 },
          {
            row: [
              { card: 'flow', order: 9 },
              { card: 'reports', order: 10 },
            ],
          },
          // How the price compares with the stock's own past multiples; after the analysts' view on one column.
          { card: 'valuation', order: 11 },
          // The theses this symbol's closes are judged against; right after the chart on one column.
          { card: 'theses', order: 4 },
          { card: 'news', order: 13 },
        ],
      },
      {
        span: 3,
        slots: [
          { card: 'grade', order: 6 },
          // Next to the theses on one column: the levels the quote is watched for.
          { card: 'alerts', order: 5 },
          { card: 'range', order: 7 },
          // What the options price for the coming month and the next earnings; after the range the closes give.
          { card: 'options', order: 8 },
          { card: 'events', order: 12 },
          // What the new filings were, in three lines; on one column after the news, before their timeline.
          { card: 'digest', order: 14 },
        ],
      },
    ],
  },
  stocksSchedule: { columns: [{ span: 12, slots: ['schedule'] }] },
};
