import type { ReactNode } from 'react';

interface Props {
  /** Page class next to `page` (colour tokens, page-only rules). */
  className: string;
  /** Content of the top bar: tabs, search, account. */
  bar: ReactNode;
  children: ReactNode;
}

/** The page frame: the top bar over the content. */
export function PageShell({ className, bar, children }: Props) {
  return (
    <main className={`page ${className}`}>
      {bar !== null && bar !== false && <header className="card page-bar">{bar}</header>}
      {children}
    </main>
  );
}
