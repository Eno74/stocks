import { chanceAbove, type ExpectedRange, RANGE_HORIZON, typicalMove } from './expectedRange.ts';
import type { StockCurrency, StockEvent } from './model.ts';
import { formatPrice } from './stocks.ts';

/** Moves from the current price whose chance of being reached at the horizon is shown. */
const MOVES = [0.1, 0.05, -0.05, -0.1] as const;

export const RANGE_TOOLTIP =
  '과거 변동성 기준 추정, 보장 아님. 지난 60거래일과 1년 변동성을 섞은 폭에, 2019~2022년 국내·미국 대형주의 21거래일 뒤 종가가 실제로 놓인 분포(두꺼운 꼬리·오름 쪽 치우침, 실적 발표가 낀 기간은 따로)를 입혀 계산합니다.';

function signed(rate: number): string {
  return `${rate >= 0 ? '+' : '−'}${Math.abs(rate * 100).toFixed(1)}%`;
}

function chance(p: number): string {
  if (p <= 0.01) return '1% 미만';
  if (p >= 0.99) return '99% 이상';
  return `${Math.round(p * 100)}%`;
}

function shortDate(date: string): string {
  return `${Number(date.slice(5, 7))}/${Number(date.slice(8, 10))}`;
}

/**
 * The one-month range as a fan: 50/80/95% bands on one bar with the current and average buy prices,
 * the band prices against the current price, and chances of finishing past a few levels.
 */
export function RangeCard({ range, current, currency, average, earnings }: {
  range: ExpectedRange;
  current: number;
  currency: StockCurrency;
  /** Average buy price when held. */
  average: number | null;
  /** Expected earnings within the window, if any. */
  earnings: StockEvent | null;
}) {
  const outer = range.bands[range.bands.length - 1] ?? { low: range.close, high: range.close };
  const marks = [outer.low, outer.high, current, ...(average === null ? [] : [average])];
  const lo = Math.min(...marks);
  const hi = Math.max(...marks);
  const at = (price: number) => (hi > lo ? ((price - lo) / (hi - lo)) * 100 : 50);
  const up = chanceAbove(range, current);
  return (
    <div className="stocks-fan">
      <div className="stocks-fan-bar" role="img" aria-label={range.bands.map((b) => `${Math.round(b.level * 100)}% 범위 ${formatPrice(b.low, currency)}~${formatPrice(b.high, currency)}`).join(', ')}>
        {[...range.bands].reverse().map((b) => (
          <span
            key={b.level}
            className={`stocks-fan-band is-${Math.round(b.level * 100)}`}
            style={{ left: `${at(b.low)}%`, width: `${at(b.high) - at(b.low)}%` }}
          />
        ))}
        <span className="stocks-fan-mark is-now" style={{ left: `${at(current)}%` }}><span>현재</span></span>
        {average !== null && <span className="stocks-fan-mark is-average" style={{ left: `${at(average)}%` }}><span>평단</span></span>}
      </div>
      <table className="stocks-fan-table">
        <tbody>
          {range.bands.map((b) => (
            <tr key={b.level}>
              <th scope="row" className="stocks-fan-level"><span className={`stocks-fan-key is-${Math.round(b.level * 100)}`} aria-hidden="true" />{Math.round(b.level * 100)}%</th>
              <td className="stocks-fan-price">{formatPrice(b.low, currency)} <span className="stocks-fan-rate">{signed(b.low / current - 1)}</span></td>
              <td className="stocks-fan-price">{formatPrice(b.high, currency)} <span className="stocks-fan-rate">{signed(b.high / current - 1)}</span></td>
            </tr>
          ))}
        </tbody>
      </table>
      <p className="stocks-fan-summary">
        평균 변동 <strong className="stocks-fan-value">±{(typicalMove(range) * 100).toFixed(1)}%</strong> · 현재가보다 오를 확률 <strong className="stocks-fan-value">{chance(up)}</strong>
      </p>
      <ul className="stocks-fan-chances" aria-label="21거래일 뒤 종가 확률">
        {MOVES.map((m) => (
          <li key={m}>
            {m > 0 ? `+${Math.round(m * 100)}% 이상` : `−${Math.round(-m * 100)}% 이하`}{' '}
            <strong className="stocks-fan-value">{chance(m > 0 ? chanceAbove(range, current * (1 + m)) : 1 - chanceAbove(range, current * (1 + m)))}</strong>
          </li>
        ))}
        {average !== null && (
          <li>평단 {formatPrice(average, currency)} 이상 <strong className="stocks-fan-value">{chance(chanceAbove(range, average))}</strong></li>
        )}
      </ul>
      {range.earnings === true && earnings !== null && (
        <p className="stocks-fan-earnings">
          실적 발표 {shortDate(earnings.date)}{earnings.estimated ? '(예상)' : ''}가 {RANGE_HORIZON}거래일 안에 있어 실적 구간 분포로 넓혀 계산했어요.
        </p>
      )}
      <p className="stocks-sub">
        {range.basis === 'blend'
          ? `마지막 종가 ${formatPrice(range.close, currency)}에서 ${RANGE_HORIZON}거래일 뒤 종가 기준. 2023~2026년 검증에서 50·80·95% 범위에 든 비율은 국내 49·80·95%, 미국 46·77·96%였어요.`
          : `마지막 종가 ${formatPrice(range.close, currency)}에서 ${RANGE_HORIZON}거래일 뒤 종가 기준. 일봉이 1년 치가 안 돼 60거래일 변동성과 정규분포로 계산했어요.`}
        {range.basis === 'blend' && range.earnings === null && ' 실적 일정을 모르는 종목이라 실적 구간을 가리지 않은 분포를 썼어요.'}
      </p>
    </div>
  );
}
