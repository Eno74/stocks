import { describe, expect, it } from 'vitest';
import { ddayLabel, easternToKst, kstToday, marketEvents, regularSessionOpen } from './marketSchedule.ts';

const find = (id: string) => marketEvents('2026-11-20', '2027-12-31').find((e) => e.id === id);

describe('easternToKst', () => {
  it('adds 14 hours in winter and 13 in summer', () => {
    expect(easternToKst('2026-12-09', 14, 0)).toEqual({ date: '2026-12-10', time: '04:00' });
    expect(easternToKst('2027-06-09', 14, 0)).toEqual({ date: '2027-06-10', time: '03:00' });
    expect(easternToKst('2027-03-10', 8, 30)).toEqual({ date: '2027-03-10', time: '22:30' });
    expect(easternToKst('2027-07-14', 8, 30)).toEqual({ date: '2027-07-14', time: '21:30' });
  });
});

describe('marketEvents', () => {
  it('moves option expiries off exchange holidays', () => {
    expect(find('kr-expiry-2027-05-12')?.title).toBe('국내 옵션 만기');
    expect(find('us-expiry-2027-06-17')?.title).toBe('미국 트리플 위칭');
    expect(find('kr-expiry-2026-12-10')?.title).toBe('국내 선물·옵션 동시만기');
  });

  it('shifts customs export releases to the next KRX business day', () => {
    expect(find('kr-exports-10-2027-9')?.date).toBe('2027-09-13');
    expect(find('kr-exports-20-2027-2')?.date).toBe('2027-02-22');
  });

  it('lists FOMC decisions on the KST date and keeps the strategy meeting separate', () => {
    expect(find('fomc-2026-12-09')).toMatchObject({ date: '2026-12-10', time: '04:00', title: 'FOMC 금리 결정' });
    expect(find('fomc-2027-10-27')?.title).toBe('FOMC 회의 (금리 결정 없음)');
  });

  it('stays within the window, sorted, and stops at the coverage end', () => {
    const events = marketEvents('2026-11-20', '2026-12-31');
    expect(events.every((e) => e.date >= '2026-11-20' && e.date <= '2026-12-31')).toBe(true);
    expect(events.map((e) => e.date)).toEqual([...events.map((e) => e.date)].sort());
    expect(events.some((e) => e.id === 'cpi-2026-11-10')).toBe(false);
    expect(marketEvents('2027-12-20', '2028-06-30').every((e) => e.date <= '2027-12-31')).toBe(true);
  });
});

describe('kstToday and ddayLabel', () => {
  it('uses the Korean date and counts whole days', () => {
    expect(kstToday(new Date('2026-11-20T15:30:00Z'))).toBe('2026-11-21');
    expect(ddayLabel('2026-11-21', '2026-11-21')).toBe('D-day');
    expect(ddayLabel('2026-11-21', '2026-12-10')).toBe('D-19');
  });
});

describe('regularSessionOpen', () => {
  const at = (iso: string) => regularSessionOpen(new Date(iso));
  it('is open during either regular session and closed between them', () => {
    expect(at('2026-12-07T00:00:00Z')).toBe(true); // Mon 09:00 Seoul
    expect(at('2026-12-07T06:29:00Z')).toBe(true); // 15:29 Seoul
    expect(at('2026-12-07T06:30:00Z')).toBe(false); // 15:30 Seoul, before New York opens
    expect(at('2026-12-07T14:30:00Z')).toBe(true); // 09:30 New York in winter
    expect(at('2026-12-07T21:00:00Z')).toBe(false); // 16:00 New York
    expect(at('2027-06-07T13:30:00Z')).toBe(true); // 09:30 New York in summer
    expect(at('2027-06-07T20:00:00Z')).toBe(false); // 16:00 New York in summer
  });

  it('is closed on weekends and listed holidays', () => {
    expect(at('2026-12-05T01:00:00Z')).toBe(false); // Sat 10:00 Seoul
    expect(at('2026-12-25T01:00:00Z')).toBe(false); // Christmas in Seoul
    expect(at('2026-12-25T15:00:00Z')).toBe(false); // and in New York
    expect(at('2026-12-31T15:00:00Z')).toBe(true); // KRX year-end close, New York open
  });
});
