// 긴급 정지: will stop every automatic order at once (docs/trading.md). Trading is not on yet, so
// it shows where it will sit, dashed and unavailable, and does nothing (styles/layout.css .pill-halt).
export function HaltButton() {
  return (
    <button type="button" className="pill pill-halt" aria-disabled="true" title="자동투자를 켜는 2027년에 씁니다">
      <svg viewBox="0 0 12 12" aria-hidden="true">
        <rect x="1.5" y="1.5" width="9" height="9" rx="1" fill="none" stroke="currentColor" strokeWidth="1.4" />
      </svg>
      <span className="pill-label">긴급 정지</span>
    </button>
  );
}
