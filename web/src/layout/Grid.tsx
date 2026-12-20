import type { CSSProperties, ReactNode } from 'react';
import { CardFoldContext } from '../lib/cardFold.ts';
import { type CardSize, rowSpans, SIZE_SPAN } from '../lib/grid.ts';

/**
 * One place of a row, `size` wide: its cards stacked top to bottom in the order written, each in a slot
 * named by its key (`data-slot`). A null or false card does not apply here and is left out.
 */
export interface Place {
  size: CardSize;
  cards: Readonly<Record<string, ReactNode>>;
}

/**
 * A page's cards on the 12-column page grid in the fixed order the page writes (styles/layout.css). A
 * place without a card gives its columns to the others in its row; a row without any goes away. With
 * `folded` every titled card starts as one ledger row that a press opens in place. `phoneHidden` names
 * slots left out on phones (640px and narrower).
 */
export function Grid({ rows, folded = false, phoneHidden = [] }: {
  rows: readonly (readonly Place[])[];
  folded?: boolean;
  phoneHidden?: readonly string[];
}) {
  return (
    <div className="layout">
      <div className="layout-grid">
        <CardFoldContext.Provider value={folded}>
          {rows.map((row, rowIndex) => {
            const cells = row.map((place) => Object.entries(place.cards).filter(([, card]) => card != null && card !== false));
            const spans = rowSpans(row.map((place) => SIZE_SPAN[place.size]), cells.map((cell) => cell.length > 0));
            return cells.some((cell) => cell.length > 0) && (
              // biome-ignore lint/suspicious/noArrayIndexKey: rows and places have no identity besides their position
              <div key={rowIndex} className="layout-row">
                {cells.map((cell, index) => cell.length > 0 && (
                  // biome-ignore lint/suspicious/noArrayIndexKey: see above
                  <div key={index} className="layout-cell" style={{ '--span': spans[index] } as CSSProperties}>
                    {cell.map(([key, card]) => (
                      <div key={key} className={phoneHidden.includes(key) ? 'layout-slot is-phone-hidden' : 'layout-slot'} data-slot={key}>
                        {card}
                      </div>
                    ))}
                  </div>
                ))}
              </div>
            );
          })}
        </CardFoldContext.Provider>
      </div>
    </div>
  );
}
