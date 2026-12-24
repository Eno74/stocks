import { useLayoutEffect, useRef } from 'react';

export interface MenuItem<T extends string> {
  id: T;
  label: string;
  /** Hash the item opens; each one is its own history entry. */
  hash: string;
}

interface Props<T extends string> {
  /** Accessible name of the menu. */
  label: string;
  items: readonly MenuItem<T>[];
  current: T;
}

/**
 * The top bar's menu: plain links to hashes, so the back button, a new tab and Tab with Enter work as
 * for any link. It scrolls sideways on its own when the bar is too narrow (styles/layout.css .top-menu),
 * and brings the current item to its middle.
 */
export function PageMenu<T extends string>({ label, items, current }: Props<T>) {
  const nav = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    void current;
    const item = nav.current?.querySelector('[aria-current]');
    if (nav.current === null || item == null) return;
    // Not scrollIntoView, which would scroll the page to the bar too.
    const box = nav.current.getBoundingClientRect();
    const at = item.getBoundingClientRect();
    nav.current.scrollLeft += at.left + at.width / 2 - (box.left + box.width / 2);
  }, [current]);
  return (
    <nav ref={nav} className="top-menu" aria-label={label}>
      {items.map((item) => (
        <a key={item.id} href={item.hash} aria-current={item.id === current ? 'page' : undefined}>
          {item.label}
        </a>
      ))}
    </nav>
  );
}
