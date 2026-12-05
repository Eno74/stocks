// What a page slot hands the card it holds: the title-row controls (move, hide, fold) that
// PageLayout backs with the page's saved card preferences. Outside a page slot, and for a card
// nested inside another card, there is none and the card shows no controls.
import { createContext, type KeyboardEvent, type PointerEvent } from 'react';

export interface CardSlotControls {
  /** Card name used in the control labels and the hidden-cards row. */
  label: string;
  collapsed: boolean;
  setCollapsed(collapsed: boolean): void;
  hide(): void;
  /** Handlers of the move handle: drag with a pointer, or ↑/↓ on the focused handle. */
  handle: {
    onPointerDown(event: PointerEvent<HTMLElement>): void;
    onKeyDown(event: KeyboardEvent<HTMLElement>): void;
  };
}

export const CardSlotContext = createContext<CardSlotControls | null>(null);
