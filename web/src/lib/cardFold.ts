// Whether the titled cards of a grid start folded to one ledger row (layout/Grid.tsx `folded`). Opening
// one is only for reading it: nothing is saved, and the page shows them folded again next time. Outside
// such a grid, and for a card nested inside another card, cards are always open.
import { createContext } from 'react';

export const CardFoldContext = createContext(false);
