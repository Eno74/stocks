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
  /** The always-visible left column (a list to pick from); null below 900px, where it is a drawer. */
  rail: ReactNode;
  /** The right column. */
  aside: ReactNode;
  /**
   * Where the right column goes once the screen is too narrow for three columns: before the main column
   * (cards to read first) or after it.
   */
  asideFirst?: boolean;
  children: ReactNode;
}

/**
 * Three columns on wide screens (styles/layout.css): the rail, the main column and the right column.
 * Narrower, the right column moves above or below the main one; below 900px the page has no rail and
 * everything stacks in one column.
 */
export function Workspace({ rail, aside, asideFirst = false, children }: Props) {
  return (
    <div className={asideFirst ? 'workspace is-aside-first' : 'workspace'}>
      {rail != null && <div className="workspace-rail">{rail}</div>}
      <div className="workspace-main">{children}</div>
      <div className="workspace-aside">{aside}</div>
    </div>
  );
}
