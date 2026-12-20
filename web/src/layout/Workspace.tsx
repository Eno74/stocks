import { type ReactNode, useSyncExternalStore } from 'react';

/** Screens this wide have the rail column (styles/layout.css); narrower ones open the rail as a drawer. */
const RAIL_COLUMN = '(min-width: 900px)';

function subscribeRailColumn(listener: () => void): () => void {
  const query = matchMedia(RAIL_COLUMN);
  query.addEventListener('change', listener);
  return () => query.removeEventListener('change', listener);
}

/** Whether the screen is wide enough for the rail column; below 900px the rail is a drawer. */
export function useRailColumn(): boolean {
  return useSyncExternalStore(subscribeRailColumn, () => matchMedia(RAIL_COLUMN).matches, () => true);
}

interface Props {
  /** The always-visible list to pick from, on a grey panel; null below 900px, where it is a drawer. */
  rail: ReactNode;
  /** The rail on the right of the main column (home) instead of the left (stock tab). */
  railEnd?: boolean;
  /** The right column. */
  aside: ReactNode;
  children: ReactNode;
}

/**
 * Up to three columns on wide screens (styles/layout.css): the rail, the main column and the right
 * column. The rail is a grey panel from the market strip to the foot of the page, its list staying in
 * view while the page scrolls. Narrower than 1280px the right column moves below the main one; below
 * 900px the page has no rail and everything stacks in one column.
 */
export function Workspace({ rail, railEnd = false, aside, children }: Props) {
  return (
    <div className={railEnd ? 'workspace is-rail-end' : 'workspace'}>
      {rail != null && <div className="workspace-rail"><div className="workspace-rail-list">{rail}</div></div>}
      <div className="workspace-main">{children}</div>
      <div className="workspace-aside">{aside}</div>
    </div>
  );
}
