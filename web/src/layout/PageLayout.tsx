import type { CSSProperties, ReactNode } from 'react';
import { type CardKey, GRID_PAGES, type GridPageId, type Slot } from '../lib/layoutConfig.ts';

interface Props<P extends GridPageId> {
  page: P;
  /** Every card the page can place; GRID_PAGES[page] decides which appear and where. */
  cards: Readonly<Record<CardKey<P>, ReactNode>>;
}

const orderStyle = (order: number | undefined): CSSProperties | undefined =>
  order === undefined ? undefined : ({ '--slot-order': order } as CSSProperties);

function slotKey(slot: Slot<string>, index: number): string {
  if (typeof slot === 'string') return slot;
  if ('card' in slot) return slot.card;
  return `row:${index}`;
}

/** Places a page's cards on the 12-column page grid as layoutConfig.ts says. */
export function PageLayout<P extends GridPageId>({ page, cards }: Props<P>) {
  const lookup = cards as Readonly<Record<string, ReactNode>>;

  function render(slot: Slot<string>, index: number): ReactNode {
    const key = slotKey(slot, index);
    if (typeof slot === 'string' || 'card' in slot) {
      const name = typeof slot === 'string' ? slot : slot.card;
      return (
        <div key={key} className="layout-slot" data-slot={name} style={orderStyle(typeof slot === 'string' ? undefined : slot.order)}>
          {lookup[name]}
        </div>
      );
    }
    return (
      <div key={key} className="layout-row">
        {slot.row.map(render)}
      </div>
    );
  }

  return (
    <div className="layout">
      <div className="layout-grid">
        {GRID_PAGES[page].columns.map((column, index) => (
          // biome-ignore lint/suspicious/noArrayIndexKey: columns have no identity besides their position in the config
          <div key={index} className="layout-col" style={{ '--span': column.span } as CSSProperties}>
            {column.slots.map(render)}
          </div>
        ))}
      </div>
    </div>
  );
}
