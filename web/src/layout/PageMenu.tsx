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
 * for any link. It scrolls sideways on its own when the bar is too narrow (styles/layout.css .top-menu).
 */
export function PageMenu<T extends string>({ label, items, current }: Props<T>) {
  return (
    <nav className="top-menu" aria-label={label}>
      {items.map((item) => (
        <a key={item.id} href={item.hash} aria-current={item.id === current ? 'page' : undefined}>
          {item.label}
        </a>
      ))}
    </nav>
  );
}
