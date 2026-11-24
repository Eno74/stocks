import { describe, expect, it } from 'vitest';
import type { StockEvent } from '../lib/model.ts';
import { eventWarning, sourceNotes, stockScheduleEvents } from './stockEvents.ts';

function event(over: Partial<StockEvent>): StockEvent {
  return {
    symbol: '005930', name: '삼성전자', kind: 'earnings', date: '2026-12-01', estimated: false, timing: null,
    amount: null, exDate: null, shares: null, source: 'dart', ...over,
  };
}

describe('eventWarning', () => {
  const events = [
    event({ date: '2026-11-21' }), // past
    event({ kind: 'dividend', date: '2026-12-10', source: 'datagokr' }),
    event({ date: '2026-11-28', estimated: true }),
    event({ symbol: 'AAPL', name: '애플', date: '2026-11-23', source: 'alphavantage' }),
  ];

  it('picks the nearest upcoming event of the symbol within two weeks', () => {
    expect(eventWarning(events, '005930', '2026-11-22')?.label).toBe('실적 D-6');
    expect(eventWarning(events, '005930', '2026-11-28')?.label).toBe('실적 D-day');
    expect(eventWarning(events, '005930', '2026-11-29')?.label).toBe('배당 D-11');
  });

  it('is null when nothing is due within two weeks', () => {
    expect(eventWarning(events, '005930', '2026-11-01')).toBeNull();
    expect(eventWarning(events, '000660', '2026-11-22')).toBeNull();
  });
});

describe('stockScheduleEvents', () => {
  it('labels estimates, amounts and US local dates', () => {
    const [row] = stockScheduleEvents([
      event({ symbol: 'AAPL', name: '애플', kind: 'dividend', date: '2026-12-05', amount: 0.26, exDate: '2026-12-04', source: 'alphavantage' }),
    ], '2026-11-22', '2027-01-01');
    expect(row).toMatchObject({ category: 'mine', region: 'US', title: '애플 배당 기준일' });
    expect(row?.detail).toBe('주당 $0.26 · 배당락 12. 4. · Alpha Vantage · 현지 날짜');
    const [estimate] = stockScheduleEvents([event({ estimated: true })], '2026-11-22', '2027-01-01');
    expect(estimate?.title).toBe('삼성전자 실적 발표 (예상)');
    expect(stockScheduleEvents([event({ date: '2027-02-01' })], '2026-11-22', '2027-01-01')).toEqual([]);
  });
});

describe('sourceNotes', () => {
  it('names the missing server key and failed sources only', () => {
    expect(sourceNotes([
      { id: 'edgar', status: 'ok', updatedAt: null },
      { id: 'dart', status: 'unconfigured', updatedAt: null },
      { id: 'alphavantage', status: 'failed', updatedAt: null },
      { id: 'datagokr', status: 'pending', updatedAt: null },
    ])).toEqual([
      '국내 실적 예상일: 설정 필요 (서버 DART_API_KEY)',
      '미국 실적 확정일·배당 기준일: Alpha Vantage에서 가져오지 못했습니다',
    ]);
  });
});
