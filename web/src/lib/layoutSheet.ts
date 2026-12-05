// Which page's 배치 편집 sheet is open. Below 1000px cards are not dragged: the page's header opens a
// sheet (LayoutStatus) that the page's grid (PageLayout) renders, since only the grid knows which cards
// the page shows.
import type { GridPageId } from './layoutConfig.ts';

let openPage: GridPageId | null = null;
const listeners = new Set<() => void>();

export function layoutSheetPage(): GridPageId | null {
  return openPage;
}

/** Opens the sheet of page, or closes it with null. */
export function setLayoutSheet(page: GridPageId | null): void {
  if (openPage === page) return;
  openPage = page;
  for (const listener of listeners) listener();
}

export function subscribeLayoutSheet(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}
