import { openTradingPanel, useTradingStatus } from '../lib/trading.ts';

// 긴급 정지: opens the trading panel at the halt's confirmation (POST /api/trading/halt,
// docs/trading.md 6). While trading is halted it reads 정지됨 and opens the panel at the resume. Dashed
// and unavailable while this server runs no engine (styles/layout.css .pill-halt).
export function HaltButton() {
  const { status } = useTradingStatus();
  const icon = (
    <svg viewBox="0 0 12 12" aria-hidden="true">
      <rect x="1.5" y="1.5" width="9" height="9" rx="1" fill="none" stroke="currentColor" strokeWidth="1.4" />
    </svg>
  );
  if (status === null || !status.running) {
    return (
      <button type="button" className="pill pill-halt" aria-disabled="true"
        title={status === null ? '자동투자 상태를 읽는 중입니다' : '이 서버에서 자동투자가 꺼져 있습니다'}>
        {icon}
        <span className="pill-label">긴급 정지</span>
      </button>
    );
  }
  const halted = status.halt === 'halted';
  return (
    <button type="button" className={halted ? 'pill pill-halt is-halted' : 'pill pill-halt is-armed'} aria-haspopup="dialog"
      title={halted ? '자동투자가 정지되어 있습니다. 눌러서 상태와 재개를 봅니다' : '자동투자를 바로 정지합니다(확인을 한 번 더 묻습니다)'}
      onClick={() => openTradingPanel(halted ? 'resume' : 'halt')}>
      {icon}
      <span className="pill-label">{halted ? '정지됨' : '긴급 정지'}</span>
    </button>
  );
}
