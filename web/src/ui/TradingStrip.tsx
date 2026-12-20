import { stocksViewOf, type TradingSub, tradingHash, useShownHash } from '../lib/route.ts';
import { useActiveAccount } from '../lib/session.ts';
import { HALT_LABEL, modeLabel, modeShort, openTradingPanel, useTradingStatus } from '../lib/trading.ts';

// The end of the market strip: the auto-trading state, which opens the trading panel, then the screens
// of the trading record (stocks/TradingScreen.tsx), the one shown marked.
const SCREENS: readonly { id: TradingSub; label: string }[] = [
  { id: 'account', label: '계좌·보유' },
  { id: 'strategy', label: '전략' },
  { id: 'orders', label: '주문 내역·로그' },
];

export function TradingStrip() {
  const { account } = useActiveAccount();
  const view = stocksViewOf(useShownHash());
  if (account === null) return null;
  return (
    <div className="strip-end">
      <TradingState />
      <nav aria-label="자동투자 화면">
        <ul className="strip-trading-links">
          {SCREENS.map((s) => (
            <li key={s.id}>
              <a href={tradingHash(s.id)} aria-current={view.tab === 'trading' && view.trading === s.id ? 'page' : undefined}>
                {s.label}
              </a>
            </li>
          ))}
        </ul>
      </nav>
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
