// The page grid's widths (layout/Grid.tsx): each page writes its rows of cards in a fixed order.

/**
 * Card widths on the 12-column grid: S 4 columns, M 6, L 8, F the full 12. The grid has 12 columns on
 * screens 900px and wider once the page's column is 600px wide; in a narrower column (the right column,
 * phones) every card takes the full width, in reading order.
 */
export type CardSize = 'S' | 'M' | 'L' | 'F';

export const SIZE_SPAN: Readonly<Record<CardSize, number>> = { S: 4, M: 6, L: 8, F: 12 };

/**
 * Column spans of a row's places once some have no card to show (a US-only card on a domestic symbol):
 * those give their columns to the shown places in proportion to their sizes, the last shown place taking
 * what rounding leaves. Null for a place not shown.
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
