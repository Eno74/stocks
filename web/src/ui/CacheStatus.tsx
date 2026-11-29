import { useState } from 'react';
import type { Cached } from '../lib/cache.ts';

export function formatTime(epochMs: number): string {
  return new Date(epochMs).toLocaleString('ko-KR', {
    month: 'numeric',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  });
}

/**
 * Shows a failed refresh together with the age of the data still on screen.
 * Renders nothing when the last refresh succeeded. label names the data source.
 */
export function CacheStatus({ cached, label = '서버 자료' }: { cached: Cached<unknown>; label?: string }) {
  if (cached.error === null) return null;
  const age =
    cached.fetchedAt === null
      ? '저장된 자료가 없습니다.'
      : `표시 중인 자료는 ${formatTime(cached.fetchedAt)}에 가져온 것입니다.`;
  return (
    <p className="cache-error" role="status">
      {label}를 갱신하지 못했습니다: {cached.error.message} {age}
    </p>
  );
}

/** Asks for a refresh. The outcome shows up through CacheStatus, so a failure is not reported twice. */
export function RefreshButton({ onRefresh }: { onRefresh: () => Promise<boolean> }) {
  const [busy, setBusy] = useState(false);
  return (
    <button
      type="button"
      className="pill pill-quiet"
      disabled={busy}
      onClick={() => {
        setBusy(true);
        onRefresh().finally(() => setBusy(false));
      }}
    >
      {busy ? '갱신 중…' : '새로 고침'}
    </button>
  );
}
