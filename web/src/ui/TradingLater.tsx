// What automatic trading adds in 2027 (docs/trading.md): shown where it will sit, struck through and
// unavailable, at the end of the market strip (styles/layout.css .strip-later).
const LATER = ['계좌·보유', '전략', '주문 내역·로그'] as const;

export function TradingLater() {
  return (
    <div className="strip-later" title="자동투자를 켜는 2027년에 엽니다">
      <span className="strip-later-year">2027</span>
      <ul aria-label="2027년에 여는 메뉴">
        {LATER.map((label) => <li key={label}>{label}</li>)}
      </ul>
    </div>
  );
}
