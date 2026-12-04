import { describe, expect, it } from 'vitest';
import {
  alertConditionText, alertDirectionFor, alertResetPrice, alertStateText, seoulTimeText, sortAlerts, validThesisNear,
} from './alerts.ts';
import type { PriceAlert } from './model.ts';

function alert(id: number, over: Partial<PriceAlert> = {}): PriceAlert {
  return {
    id,
    symbol: '0DEMO1',
    name: '가람전자',
    currency: 'KRW',
    direction: 'above',
    price: 10000,
    createdAt: '2026-11-30T01:00:00Z',
    armed: true,
    firedAt: null,
    firedPrice: null,
    ...over,
  };
}

describe('price alerts', () => {
  it('takes the side of the current price the level is on', () => {
    expect(alertDirectionFor(11000, 10000)).toBe('above');
    expect(alertDirectionFor(9000, 10000)).toBe('below');
    expect(alertDirectionFor(10000, 10000)).toBeNull();
    expect(alertDirectionFor(9000, null)).toBeNull();
    expect(alertDirectionFor(0, 10000)).toBeNull();
  });

  it('writes the condition and the state', () => {
    expect(alertConditionText(alert(1))).toBe('10,000원 이상');
    expect(alertConditionText(alert(1, { currency: 'USD', direction: 'below', price: 182.5, symbol: 'ACM1' }))).toBe('$182.50 이하');
    expect(alertStateText(alert(1))).toBe('대기 중');
    // Fired at 10:01 Seoul: silent until the price is back under 9,900원.
    const fired = alert(1, { armed: false, firedAt: '2026-12-03T01:01:00Z', firedPrice: 10050 });
    expect(alertStateText(fired)).toBe('알림 보냄 12/3 10:01(10,050원) · 9,900원 아래로 내려가면 다시 대기');
    expect(alertStateText({ ...fired, direction: 'below' })).toBe('알림 보냄 12/3 10:01(10,050원) · 10,100원 위로 올라가면 다시 대기');
    expect(alertStateText({ ...fired, armed: true })).toBe('대기 중 · 지난 알림 보냄 12/3 10:01(10,050원)');
    expect(alertResetPrice(alert(1, { direction: 'below' }))).toBeCloseTo(10100);
  });

  it('writes Seoul time whatever the browser zone is', () => {
    // 23:30 UTC is 08:30 the next day in Seoul.
    expect(seoulTimeText('2026-12-31T23:30:00Z')).toBe('1/1 08:30');
  });

  it('orders by symbol, then level', () => {
    const list = [alert(1, { symbol: 'ACM1', price: 5 }), alert(2, { price: 20000 }), alert(3, { price: 9000 })];
    expect(sortAlerts(list).map((a) => a.id)).toEqual([3, 2, 1]);
  });

  it('accepts a thesis distance from 0 to 20 percent', () => {
    expect(validThesisNear(0)).toBe(true);
    expect(validThesisNear(2.5)).toBe(true);
    expect(validThesisNear(20)).toBe(true);
    expect(validThesisNear(20.5)).toBe(false);
    expect(validThesisNear(-1)).toBe(false);
    expect(validThesisNear(Number.NaN)).toBe(false);
  });
});
