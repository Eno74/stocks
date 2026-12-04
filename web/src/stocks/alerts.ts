// Discord price and thesis alerts: wording and order of the settings the server keeps
// (/api/stocks/alerts). The server checks the quotes during the regular session and sends.
import type { PriceAlert, PriceAlertDirection } from './model.ts';
import { formatPrice } from './stocks.ts';

/** How far (percent of the level) the quote moves back before a fired alert can fire again: the server's alertResetBand. */
export const ALERT_RESET_PERCENT = 1;
export const MAX_THESIS_NEAR = 20;
export const MAX_PRICE_ALERTS = 50;

export const ALERT_DIRECTION_LABELS: Readonly<Record<PriceAlertDirection, string>> = { above: '이상', below: '이하' };

export const ALERT_RULES =
  `국내는 09:00~15:30(서울), 미국은 09:30~16:00(뉴욕) 정규장의 거래일에만 1분마다 토스 시세를 봅니다. ` +
  `가격이 기준에 닿으면 한 번 알리고, 기준에서 ${ALERT_RESET_PERCENT}% 넘게 되돌아간 뒤 다시 닿아야 또 알립니다. ` +
  '가설 근접은 진행 중인 가설의 목표가까지 남은 폭이 정한 거리 안에 들면 알리며, 판정은 그대로 종가로 합니다.';

/** The direction the server gives a level against the current price; null when equal (refused) or the price is unknown. */
export function alertDirectionFor(level: number, price: number | null): PriceAlertDirection | null {
  if (price === null || !(level > 0) || level === price) return null;
  return level > price ? 'above' : 'below';
}

/** 75,000원 이상 */
export function alertConditionText(alert: PriceAlert): string {
  return `${formatPrice(alert.price, alert.currency)} ${ALERT_DIRECTION_LABELS[alert.direction]}`;
}

/** 12/3 10:01 in Seoul (no daylight saving), whatever the browser's time zone. */
export function seoulTimeText(iso: string): string {
  const t = new Date(Date.parse(iso) + 9 * 3_600_000);
  return `${t.getUTCMonth() + 1}/${t.getUTCDate()} ${String(t.getUTCHours()).padStart(2, '0')}:${String(t.getUTCMinutes()).padStart(2, '0')}`;
}

/** The price the quote has to pass on its way back before a fired alert is armed again. */
export function alertResetPrice(alert: PriceAlert): number {
  const band = ALERT_RESET_PERCENT / 100;
  return alert.direction === 'above' ? alert.price * (1 - band) : alert.price * (1 + band);
}

/** Waiting, or when and at what it fired and what arms it again. */
export function alertStateText(alert: PriceAlert): string {
  const fired = alert.firedAt === null ? '' : `알림 보냄 ${seoulTimeText(alert.firedAt)}` +
    (alert.firedPrice === null ? '' : `(${formatPrice(alert.firedPrice, alert.currency)})`);
  if (alert.armed) return fired === '' ? '대기 중' : `대기 중 · 지난 ${fired}`;
  const back = alert.direction === 'above' ? '아래로 내려가면' : '위로 올라가면';
  return `${fired} · ${formatPrice(alertResetPrice(alert), alert.currency)} ${back} 다시 대기`;
}

/** The server's order: by symbol, then level. */
export function sortAlerts(alerts: readonly PriceAlert[]): PriceAlert[] {
  return [...alerts].sort((a, b) => (a.symbol < b.symbol ? -1 : a.symbol > b.symbol ? 1 : a.price - b.price || a.id - b.id));
}

/** A thesis distance the server takes: a number from 0 to MAX_THESIS_NEAR. */
export function validThesisNear(value: number): boolean {
  return Number.isFinite(value) && value >= 0 && value <= MAX_THESIS_NEAR;
}
