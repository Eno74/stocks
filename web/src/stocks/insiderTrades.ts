// Insider and major-holder trades card (#16): labels and amounts.
import type { InsiderSummary, StockCurrency, StockInsiderTrade } from './model.ts';

/** Form 4 transaction codes (SEC Form 4 General Instructions 8) in a few words. */
const FORM4_CODES: Readonly<Record<string, string>> = {
  P: '장내 매수',
  S: '장내 매도',
  A: '보상 지급',
  M: '옵션 행사',
  X: '옵션 행사',
  C: '전환',
  F: '세금 납부용 처분',
  G: '증여',
  D: '회사에 처분',
  J: '기타',
  W: '상속',
  I: '재량 거래',
  K: '스왑',
  L: '소량 취득',
  Z: '신탁',
  V: '자발 보고',
  E: '단기 파생 만료',
  H: '장기 파생 만료',
  O: '외가격 파생 행사',
  U: '공개매수 처분',
};

/** What happened in a trade: the Form 4 code in words ("S" → 장내 매도) or DART's 보고사유. */
export function insiderCodeLabel(trade: Pick<StockInsiderTrade, 'form' | 'code'>): string {
  if (trade.code === '') return '보고서 순변동';
  if (trade.form === '4') return FORM4_CODES[trade.code] ?? `코드 ${trade.code}`;
  return trade.code;
}

const WHOLE = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 0 });
const ONE_DIGIT = new Intl.NumberFormat('ko-KR', { minimumFractionDigits: 1, maximumFractionDigits: 1 });

/** An amount of money, short: 1.2조원, 35억원, 3.4억원, 820만원, 5,000원; $1.2B, $3.4M, $56K, $789. */
export function formatTradeValue(value: number, currency: StockCurrency): string {
  const abs = Math.abs(value);
  if (currency === 'KRW') {
    if (abs >= 1e12) return `${ONE_DIGIT.format(abs / 1e12)}조원`;
    if (abs >= 1e10) return `${WHOLE.format(abs / 1e8)}억원`;
    if (abs >= 1e8) return `${ONE_DIGIT.format(abs / 1e8)}억원`;
    if (abs >= 1e4) return `${WHOLE.format(abs / 1e4)}만원`;
    return `${WHOLE.format(abs)}원`;
  }
  if (abs >= 1e9) return `$${(abs / 1e9).toFixed(1)}B`;
  if (abs >= 1e6) return `$${(abs / 1e6).toFixed(1)}M`;
  if (abs >= 1e3) return `$${(abs / 1e3).toFixed(0)}K`;
  return `$${abs.toFixed(0)}`;
}

/** A signed amount: +35억원, −$3.4M; zero is 0원 or $0. */
export function formatSignedTradeValue(value: number, currency: StockCurrency): string {
  if (value === 0) return currency === 'KRW' ? '0원' : '$0';
  return `${value > 0 ? '+' : '−'}${formatTradeValue(value, currency)}`;
}

/** Net open-market buying of a window: shares and value (bought − sold). */
export function insiderNet(summary: InsiderSummary): { shares: number; value: number } {
  return { shares: summary.boughtShares - summary.soldShares, value: summary.boughtValue - summary.soldValue };
}

/** "3건 · 2명"; "없음" without trades. */
export function tradeCountText(trades: number, people: number): string {
  return trades === 0 ? '없음' : `${trades}건 · ${people}명`;
}

/** "최근 1년" for 365 days, "최근 90일" otherwise. */
export function windowLabel(days: number): string {
  return days === 365 ? '최근 1년' : `최근 ${days}일`;
}
