// Card shell of every page section (styles/layout.css).
import type { HTMLAttributes, ReactNode } from 'react';
import { useId } from 'react';

export interface CardProps extends Omit<HTMLAttributes<HTMLElement>, 'title'> {
  /** Heading with the accent dot; the card is labelled by it unless aria-label is given. */
  title?: ReactNode;
  titleClassName?: string;
  /** Inline text after the title (totals, "as of" times). */
  meta?: ReactNode;
  /** Controls at the end of the head. */
  actions?: ReactNode;
  as?: 'section' | 'article' | 'nav' | 'li' | 'div';
  bodyClassName?: string;
}

export function Card({
  title,
  titleClassName,
  meta,
  actions,
  as: Element = 'section',
  className,
  bodyClassName,
  children,
  ...rest
}: CardProps) {
  const titleId = useId();
  const labelled = title !== undefined && rest['aria-label'] === undefined && rest['aria-labelledby'] === undefined;
  return (
    <Element className={className ? `card ${className}` : 'card'} aria-labelledby={labelled ? titleId : undefined} {...rest}>
      {(title !== undefined || actions !== undefined) && (
        <header className="card-head">
          {title !== undefined && (
            <h2 id={titleId} className={titleClassName ? `card-title ${titleClassName}` : 'card-title'}>
              {title}
            </h2>
          )}
          {meta}
          {actions !== undefined && <div className="card-actions">{actions}</div>}
        </header>
      )}
      <div className={bodyClassName ? `card-body ${bodyClassName}` : 'card-body'}>{children}</div>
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
