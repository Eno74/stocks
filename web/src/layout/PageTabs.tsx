import type { ReactNode } from 'react';
import { pushHash } from '../lib/route.ts';

export interface PageTab<T extends string> {
  id: T;
  label: string;
  /** Hash of the tab; each tab is its own history entry. */
  hash: string;
  /** One line under the label: the tab's key figure ("등급 +1, 범위 …", "외국인 5일 +31억"). */
  note?: ReactNode;
}

interface TabsProps<T extends string> {
  /** Id prefix of the tabs and their panel (`<name>-tab-<id>`, `<name>-tabpanel`). */
  name: string;
  /** Accessible name of the tab list. */
  label: string;
  tabs: readonly PageTab<T>[];
  current: T;
  /** Class next to `page-tabs` (a look other than the page bar's). */
  className?: string;
}

/**
 * Tabs that each push their own hash, so the browser's back button walks back through the tabs.
 */
export function PageTabs<T extends string>({ name, label, tabs, current, className }: TabsProps<T>) {
  return (
    <div className={className ? `page-tabs ${className}` : 'page-tabs'} role="tablist" aria-label={label}>
      {tabs.map((tab) => (
        <button
          key={tab.id}
          type="button"
          role="tab"
          id={`${name}-tab-${tab.id}`}
          aria-selected={current === tab.id}
          aria-controls={`${name}-tabpanel`}
          className="page-tab"
          onClick={() => pushHash(tab.hash)}
        >
          {tab.label}
          {tab.note}
        </button>
      ))}
    </div>
  );
}

/** The panel of the shown tab of PageTabs with the same `name`. */
export function PageTabPanel({ name, current, children }: { name: string; current: string; children: ReactNode }) {
  return (
    <div className="page-tabpanel" role="tabpanel" id={`${name}-tabpanel`} aria-labelledby={`${name}-tab-${current}`}>
      {children}
    </div>
  );
}
