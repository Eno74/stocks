// Lets cards ask for a re-fetch of a data source without importing how it is
// fetched. The page registers the refreshers once at start-up (bootstrap.ts);
// cards call requestRefresh, which reports the outcome only.

export const REFRESH_TARGETS = ['stocksMarket', 'stocksEvents', 'stocksWeather', 'stocksGrades', 'stocksFigures', 'stocksCalendar'] as const;

export type RefreshTarget = (typeof REFRESH_TARGETS)[number];

/** Resolves true when the target's cache holds no error afterwards. Never rejects. */
export type Refresher = () => Promise<boolean>;

let refreshers: Readonly<Record<RefreshTarget, Refresher>> | null = null;

/** How many mounted views show each target; the periodic refresh fetches only those. */
const activeTargets = new Map<RefreshTarget, number>();

/** Marks a target as on screen until the returned function is called. */
export function trackRefreshTarget(target: RefreshTarget): () => void {
  activeTargets.set(target, (activeTargets.get(target) ?? 0) + 1);
  let tracked = true;
  return () => {
    if (!tracked) return;
    tracked = false;
    const left = (activeTargets.get(target) ?? 1) - 1;
    if (left <= 0) activeTargets.delete(target);
    else activeTargets.set(target, left);
  };
}

export function isRefreshTargetActive(target: RefreshTarget): boolean {
  return activeTargets.has(target);
}

export function registerRefreshers(next: Readonly<Record<RefreshTarget, Refresher>>): void {
  refreshers = next;
}

/** Re-fetches a target. Resolves false when the refresh failed or no refresher is registered; it never rejects. */
export async function requestRefresh(target: RefreshTarget): Promise<boolean> {
  if (refreshers === null) return false;
  try {
    return await refreshers[target]();
  } catch {
    return false;
  }
}
