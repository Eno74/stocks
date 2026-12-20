import type { ReactNode } from 'react';

const MAIN_ID = 'page-main';

interface Props {
  /** Page class on the whole frame (colour tokens, page-only rules). */
  className: string;
  /** Content of the top bar: menu, search, controls; null shows no bar. */
  bar: ReactNode;
  /** The strip under the top bar (styles/layout.css .strip). */
  strip?: ReactNode;
  children: ReactNode;
}

/**
 * The page frame: the top bar and the strip from edge to edge, then the content. A link that shows on
 * the first Tab skips the bar and the strip.
 */
export function PageShell({ className, bar, strip, children }: Props) {
  return (
    <div className={`page-shell ${className}`}>
      {bar != null && (
        <>
          <a
            className="skip-link"
            href={`#${MAIN_ID}`}
            onClick={(event) => {
              // The hash picks the view, so the skip moves focus instead of following the link.
              event.preventDefault();
              document.getElementById(MAIN_ID)?.focus();
            }}
          >
            본문으로 건너뛰기
          </a>
          <header className="top-bar">{bar}</header>
          {strip}
        </>
      )}
      <main id={MAIN_ID} tabIndex={-1} className="page">{children}</main>
    </div>
  );
}
