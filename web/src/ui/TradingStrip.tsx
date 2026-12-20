import { useActiveAccount } from '../lib/session.ts';
import { HALT_LABEL, modeLabel, modeShort, openTradingPanel, useTradingStatus } from '../lib/trading.ts';

// The end of the market strip: the auto-trading state, which opens the trading panel, then what trading
// adds in 2027 (docs/trading.md), struck through and unavailable (styles/layout.css .strip-later).
const LATER = ['계좌·보유', '전략', '주문 내역·로그'] as const;

export function TradingStrip() {
  const { account } = useActiveAccount();
  return (
    <div className="strip-later">
      {account !== null && <TradingState />}
      <div className="strip-later-soon" title="자동투자 화면은 2027년에 엽니다">
        <span className="strip-later-year">2027</span>
        <ul aria-label="2027년에 여는 메뉴">
          {LATER.map((label) => <li key={label}>{label}</li>)}
        </ul>
      </div>
    </div>
  );
}

/** "자동투자 페이퍼 정지", the halt state toned; a press opens the panel. */
function TradingState() {
  const { status, error } = useTradingStatus();
  if (status === null) {
    return error === null ? null : <span className="strip-trading" title={error}>자동투자 상태 —</span>;
  }
  return (
    <button type="button" className="strip-trading" aria-haspopup="dialog" title={`자동투자 ${modeLabel(status)}: 상태와 정지·재개`}
      onClick={() => openTradingPanel(status.halt === 'active' ? null : 'resume')}>
      <span className="strip-name">자동투자</span>
      <span>{modeShort(status)}</span>
      {status.running && <span className={`trading-halt is-${status.halt}`}>{HALT_LABEL[status.halt]}</span>}
    </button>
  );
}
