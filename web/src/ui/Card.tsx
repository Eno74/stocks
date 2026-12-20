// Every page section (styles/layout.css): a title row and a body, without a frame; titles, rules and
// space group what belongs together. One title row for every card: title, then meta. In a grid whose
// cards start folded (lib/cardFold.ts) a titled card is one ledger row (title, key figure, the fold
// button between hairlines) until it is opened in place.
import type { HTMLAttributes, ReactNode } from 'react';
import { useContext, useId, useState } from 'react';
import { CardFoldContext } from '../lib/cardFold.ts';

export interface CardProps extends Omit<HTMLAttributes<HTMLElement>, 'title'> {
  /** Heading; the card is labelled by it unless aria-label is given. */
  title?: ReactNode;
  titleClassName?: string;
  /** Short text beside the title: as-of time, source, scope. */
  meta?: ReactNode;
  /**
   * The card's key figure ("38.2% 공매도", "오늘 2건"), shown in place of the meta while the card is
   * folded to its ledger row (card rules §4); without one a folded card keeps its meta.
   */
  summary?: ReactNode;
  /** Period and view switches; the start of the body's first line. */
  toolbar?: ReactNode;
  /** Secondary toggles (chart overlays and the like); the end of the body's first line. */
  actions?: ReactNode;
  as?: 'section' | 'article' | 'nav' | 'li' | 'div';
  bodyClassName?: string;
}

export function Card({
  title,
  titleClassName,
  meta,
  summary,
  toolbar,
  actions,
  as: Element = 'section',
  className,
  bodyClassName,
  children,
  ...rest
}: CardProps) {
  const titleId = useId();
  const bodyId = useId();
  // Only a titled card has a title row to fold to.
  const foldable = useContext(CardFoldContext) && title !== undefined;
  const [open, setOpen] = useState(false);
  const collapsed = foldable && !open;
  const labelled = title !== undefined && rest['aria-label'] === undefined && rest['aria-labelledby'] === undefined;
  const classes = ['card', collapsed && 'is-collapsed', className].filter(Boolean).join(' ');
  return (
    <Element className={classes} aria-labelledby={labelled ? titleId : undefined} {...rest}>
      {title !== undefined && (
        // A press anywhere on a folded row opens it; keyboards use the row's fold button.
        // biome-ignore lint/a11y/noStaticElementInteractions: the fold button is the control, this only widens its target
        <header
          className="card-head"
          onClick={collapsed
            ? (event) => {
              if (!(event.target as Element).closest('button, a, input, select, textarea')) setOpen(true);
            }
            : undefined}
        >
          <div className="card-heading">
            <h2 id={titleId} className={titleClassName ? `card-title ${titleClassName}` : 'card-title'}>
              {title}
            </h2>
            {collapsed && summary != null && summary !== ''
              ? <span className="card-meta card-summary">{summary}</span>
              : meta !== undefined && <span className="card-meta">{meta}</span>}
          </div>
          {foldable && (
            <span className="card-controls">
              <button
                type="button"
                className="card-control"
                aria-expanded={!collapsed}
                aria-controls={bodyId}
                aria-describedby={titleId}
                aria-label={collapsed ? '펼치기' : '접기'}
                title={collapsed ? '펼치기' : '접기'}
                onClick={() => setOpen(collapsed)}
              >
                <svg viewBox="0 0 16 16" aria-hidden="true" className="is-stroke">
                  <path d={collapsed ? 'M4 6l4 4 4-4' : 'M4 10l4-4 4 4'} />
                </svg>
              </button>
            </span>
          )}
        </header>
      )}
      <div id={bodyId} className={bodyClassName ? `card-body ${bodyClassName}` : 'card-body'} hidden={collapsed}>
        {(toolbar !== undefined || actions !== undefined) && (
          <div className="card-toolbar">
            {toolbar}
            {actions !== undefined && <div className="card-actions">{actions}</div>}
          </div>
        )}
        {/* A card inside this one does not fold on its own. */}
        <CardFoldContext.Provider value={false}>{children}</CardFoldContext.Provider>
      </div>
    </Element>
  );
}

/**
 * Loading, empty and failed states inside a card. Data that has never been
 * fetched and an empty result are different states; say which one it is.
 */
export function CardState({ kind, children }: { kind: 'loading' | 'empty' | 'error'; children: ReactNode }) {
  if (kind === 'error') return <p className="cache-error" role="alert">{children}</p>;
  return (
    <p className="card-note" role={kind === 'loading' ? 'status' : undefined}>
      {children}
    </p>
  );
}
