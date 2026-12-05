import type { ReactNode } from 'react';

interface Props {
  /** The always-visible left column (a list to pick from); none on phones. */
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
 * Narrower, the right column moves above or below the main one; below 900px the rail goes away and
 * everything stacks in one column.
 */
export function Workspace({ rail, aside, asideFirst = false, children }: Props) {
  return (
    <div className={asideFirst ? 'workspace is-aside-first' : 'workspace'}>
      <div className="workspace-rail">{rail}</div>
      <div className="workspace-main">{children}</div>
      <div className="workspace-aside">{aside}</div>
    </div>
  );
}
