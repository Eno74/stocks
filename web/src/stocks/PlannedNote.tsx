/** Muted stand-in for a section whose data the app cannot get yet; never shows sample numbers. */
export function PlannedNote({ what, compact = false }: { what?: string; compact?: boolean }) {
  if (compact) return <span className="stocks-planned-chip">예정</span>;
  return <p className="stocks-planned">{what === undefined ? '기능 추가 예정' : `${what} · 기능 추가 예정`}</p>;
}
