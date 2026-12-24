import { afterEach, describe, expect, it } from 'vitest';
import { caches } from '../lib/cache.ts';
import {
  addSessions, ddayLabel, easternToKst, kstToday, type MarketEvent, marketEvents, marketSession, marketSessionText, regularSessionOpen,
  upcomingRows, type Venue, venueStatus, venueStatusText, venueStatusWhen,
} from './marketSchedule.ts';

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

  it('lists the index reviews at the close the funds trade them', () => {
    // The KOSPI 200 regular review applies the day after the June and December expiry.
    expect(find('kospi200-review-2027-06-10')).toMatchObject({ kind: 'index-review', category: 'flow', title: '코스피200 정기변경 종가 반영',
      detail: '추종 자금이 이날 종가에 사고팖 · 6/11 적용' });
    expect(find('kospi200-review-2026-12-10')?.detail).toBe('추종 자금이 이날 종가에 사고팖 · 12/11 적용');
    expect(find('kospi200-review-2027-03-11')).toBeUndefined();
    // MSCI: the announcement on its own date, the changes at the KRX close before the effective Monday.
    expect(find('msci-announce-2027-02')).toMatchObject({ date: '2027-02-09', region: 'US', title: 'MSCI 2월 리뷰 발표' });
    expect(find('msci-close-2027-02')).toMatchObject({ date: '2027-02-26', region: 'KR', detail: '추종 자금이 이날 종가에 사고팖 · 3/1 적용' });
    expect(find('msci-close-2027-05')?.date).toBe('2027-05-27');
  });

  it('lists FOMC decisions on the KST date and keeps the strategy meeting separate', () => {
    expect(find('fomc-2026-12-09')).toMatchObject({ date: '2026-12-10', time: '04:00', title: 'FOMC 금리 결정' });
    expect(find('fomc-2027-10-27')?.title).toBe('FOMC 회의 (금리 결정 없음)');
  });

  it('lists the days an exchange is closed, both on one date as one event', () => {
    const closures = marketEvents('2026-12-24', '2027-01-20').filter((e) => e.category === 'closure');
    expect(closures.map((e) => `${e.date} ${e.title} · ${e.detail}`)).toEqual([
      '2026-12-25 국내·미국 증시 휴장 · 거래소 휴장 (현지 날짜)', '2026-12-31 국내 증시 휴장 · 거래소 휴장',
      '2027-01-01 국내·미국 증시 휴장 · 거래소 휴장 (현지 날짜)', '2027-01-18 미국 증시 휴장 · 거래소 휴장 (현지 날짜)',
    ]);
  });

  it('stays within the window, sorted, and stops at the coverage end', () => {
    const events = marketEvents('2026-11-20', '2026-12-31');
    expect(events.every((e) => e.date >= '2026-11-20' && e.date <= '2026-12-31')).toBe(true);
    expect(events.map((e) => e.date)).toEqual([...events.map((e) => e.date)].sort());
    expect(events.some((e) => e.id === 'cpi-2026-11-10')).toBe(false);
    expect(marketEvents('2027-12-20', '2028-06-30').every((e) => e.date <= '2027-12-31')).toBe(true);
  });
});

describe('upcomingRows', () => {
  const event = (date: string, over: Partial<MarketEvent>): MarketEvent => ({
    id: `${over.kind}-${date}-${over.title}`, date, time: null, kind: 'closure', category: 'closure', region: 'KR', title: '휴장', detail: 'd', ...over,
  });
  const earnings = (date: string, title: string) => event(date, { kind: 'earnings', category: 'mine', title });

  it('keeps the watched earnings and stays in date order', () => {
    const days = ['12-24', '12-25', '12-26', '12-28', '12-29', '12-30', '12-31'].map((d) => event(`2026-${d}`, {}));
    const { shown, hidden } = upcomingRows([...days, event('2027-01-04', { kind: 'exports', category: 'economy' }), earnings('2027-01-07', '실적')], 4);
    expect(shown.map((e) => e.date)).toEqual(['2026-12-24', '2026-12-25', '2026-12-26', '2027-01-07']);
    expect(hidden).toBe(5);
  });

  it('fills the list with earnings alone when there are as many', () => {
    const { shown, hidden } = upcomingRows([event('2026-12-24', {}), earnings('2027-01-05', 'a'), earnings('2027-01-06', 'b'), earnings('2027-01-07', 'c')], 2);
    expect(shown.map((e) => e.title)).toEqual(['a', 'b']);
    expect(hidden).toBe(2);
  });

  it('puts one date’s closures and special hours in one row', () => {
    const { shown, hidden } = upcomingRows([
      event('2026-12-31', { title: '국내 증시 휴장', detail: '연말' }),
      event('2026-12-31', { title: '미국 증시 13:00 조기 폐장(현지)', detail: '한국 시간', region: 'US' }),
      event('2026-12-31', { kind: 'cpi', category: 'economy', title: 'CPI', time: '22:30' }),
    ], 8);
    expect(shown.map((e) => `${e.title} · ${e.detail}`)).toEqual(['국내 증시 휴장, 미국 증시 13:00 조기 폐장(현지) · 연말 / 한국 시간', 'CPI · d']);
    expect(hidden).toBe(0);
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

describe('marketSession', () => {
  const text = (market: 'KR' | 'US', iso: string) => marketSessionText(marketSession(market, new Date(iso)), new Date(iso));
  it('counts down to the close of an open session', () => {
    expect(marketSession('KR', new Date('2026-12-07T05:32:00Z'))).toEqual({ open: true, next: Date.parse('2026-12-07T06:30:00Z') });
    expect(text('KR', '2026-12-07T05:32:00Z')).toBe('15:30 마감 · 58분 남음'); // Mon 14:32 Seoul
    expect(text('KR', '2026-12-07T00:00:00Z')).toBe('15:30 마감 · 6시간 30분 남음');
  });

  it('names the next open in Seoul time, with New York daylight saving', () => {
    expect(text('US', '2026-12-07T05:32:00Z')).toBe('23:30 개장'); // winter: 09:30 New York is 23:30 Seoul
    expect(text('US', '2027-06-07T05:32:00Z')).toBe('22:30 개장'); // summer
    expect(text('KR', '2026-12-07T23:00:00Z')).toBe('09:00 개장'); // Tue 08:00 Seoul
    expect(text('KR', '2026-12-07T07:00:00Z')).toBe('내일 09:00 개장'); // Mon after the close
  });

  it('skips weekends and listed holidays', () => {
    expect(text('KR', '2026-12-05T01:00:00Z')).toBe('12/7(월) 09:00 개장'); // Sat
    expect(text('KR', '2026-12-24T07:00:00Z')).toBe('12/28(월) 09:00 개장'); // Christmas, then the weekend
    expect(marketSession('US', new Date('2026-12-25T15:00:00Z')).open).toBe(false);
    expect(text('KR', '2027-04-30T07:00:00Z')).toBe('5/4(화) 09:00 개장'); // Labor Day substitute 2027-05-03
  });
});

const venue = (v: Venue, iso: string) => venueStatusText(venueStatus(v, new Date(iso)), new Date(iso));

describe('the server market calendar', () => {
  afterEach(() => {
    caches.stocksCalendar.set({ data: null, fetchedAt: null, error: null });
  });
  const load = () => caches.stocksCalendar.set({
    data: {
      markets: [
        {
          market: 'KR', from: '2027-10-20', to: '2027-12-31',
          closed: [{ date: '2027-11-17', name: null }, { date: '2027-12-27', name: '성탄절 대체' }, { date: '2027-12-31', name: '연말 휴장' }],
          hours: [{ date: '2027-11-18', open: '10:00', close: '16:30' }], source: 'toss', fetchedAt: '2027-11-15T22:00:00Z',
        },
        {
          market: 'US', from: '2027-10-19', to: '2027-12-31',
          closed: [{ date: '2027-11-25', name: '추수감사절' }, { date: '2027-12-24', name: '성탄절 대체' }],
          hours: [{ date: '2027-11-26', open: '09:30', close: '13:00' }], source: null, fetchedAt: null,
        },
      ],
      events: [{
        date: '2027-11-29', market: 'KR', kind: 'distribution', symbol: '0DTF03', title: '가람 코리아대형주 분배락',
        detail: '기준일 11/30 · 지난 1년 2·5·8·11월 분배로 추정', estimated: true, source: 'yahoo', fetchedAt: '2027-11-15T22:00:00Z',
      }],
    },
    fetchedAt: Date.parse('2027-11-16T00:00:00Z'),
    error: null,
  });
  const text = (market: 'KR' | 'US', iso: string) => marketSessionText(marketSession(market, new Date(iso)), new Date(iso));

  it('moves the session on days of special hours', () => {
    load();
    expect(text('KR', '2027-11-18T00:30:00Z')).toBe('10:00 개장'); // 09:30 Seoul on the exam day
    expect(text('KR', '2027-11-18T07:00:00Z')).toBe('16:30 마감 · 30분 남음'); // 16:00 Seoul
    expect(text('US', '2027-11-26T17:30:00Z')).toBe('03:00 마감 · 30분 남음'); // 12:30 New York, early close
    expect(marketSession('US', new Date('2027-11-26T18:30:00Z')).open).toBe(false); // 13:30 New York
  });

  it('lists the projected ETF distribution ex-dates it stores among the own events', () => {
    load();
    expect(marketEvents('2027-11-20', '2027-11-30').find((e) => e.kind === 'distribution')).toMatchObject({
      date: '2027-11-29', category: 'mine', symbol: '0DTF03', title: '가람 코리아대형주 분배락', estimated: true,
    });
  });

  it('names the holidays and lists the days of special hours', () => {
    load();
    const closures = marketEvents('2027-11-15', '2027-12-31').filter((e) => e.category === 'closure');
    expect(closures.map((e) => `${e.date} ${e.title} · ${e.detail}`)).toEqual([
      '2027-11-17 국내 증시 휴장 · 거래소 휴장', '2027-11-18 국내 증시 10:00~16:30 정규장 · 정규장 10:00~16:30',
      '2027-11-25 미국 증시 휴장 · 추수감사절 (현지 날짜)', '2027-11-26 미국 증시 13:00 조기 폐장(현지) · 한국 시간 11/27 03:00 마감 (현지 날짜)',
      '2027-12-24 미국 증시 휴장 · 성탄절 대체 (현지 날짜)', '2027-12-27 국내 증시 휴장 · 성탄절 대체', '2027-12-31 국내 증시 휴장 · 연말 휴장',
    ]);
  });

  it('closes the days it lists, and the tables answer outside its dates', () => {
    load();
    expect(text('KR', '2027-11-16T07:00:00Z')).toBe('11/18(목) 10:00 개장'); // a closure the tables do not have
    expect(addSessions('2027-11-16', 1, 'KR')).toBe('2027-11-18');
    expect(addSessions('2027-12-30', 1, 'KR')).toBe('2028-01-03'); // no server date, no table entry
    expect(addSessions('2027-10-01', 1, 'KR')).toBe('2027-10-05'); // the table's 2027-10-04 before the server's dates
  });

  it('names the holiday a venue is closed for, and moves the venues on special hours', () => {
    load();
    expect(venue('KRX', '2027-12-27T03:00:00Z')).toBe('휴장(성탄절 대체) · 장전 시간외까지 20시간 30분'); // Mon noon Seoul
    expect(venue('NXT', '2027-12-27T03:00:00Z')).toBe('휴장(성탄절 대체) · 프리마켓까지 20시간');
    expect(venue('NYSE', '2027-11-25T15:00:00Z')).toBe('휴장(추수감사절) · 프리마켓까지 18시간'); // Thanksgiving 10:00 New York
    // Wed 2027-11-17 noon Seoul, a closure without a name; the exam day after opens at 10:00.
    expect(venue('KRX', '2027-11-17T03:00:00Z')).toBe('휴장 · 장전 시간외까지 21시간 30분');
    // Exam day 2027-11-18: KRX 10:00–16:30, NXT without its pre-market, main until 16:20, after from 16:40.
    expect(venue('KRX', '2027-11-18T00:45:00Z')).toBe('장전 시간외 · 15분 남음'); // 09:45 Seoul
    expect(venue('NXT', '2027-11-17T23:30:00Z')).toBe('닫힘 · 메인마켓까지 1시간 30분'); // 08:30 Seoul
    expect(venue('NXT', '2027-11-18T07:25:00Z')).toBe('닫힘 · 애프터마켓까지 15분'); // 16:25 Seoul
    // Early close 2027-11-26: the regular session ends at 13:00 New York, after-hours at 17:00.
    expect(venue('NASDAQ', '2027-11-26T18:30:00Z')).toBe('애프터마켓 · 3시간 30분 남음'); // 13:30 New York
  });
});

describe('venueStatus', () => {
  it('walks KRX through its sessions on a usual day', () => {
    // Mon 2026-12-07 in Seoul.
    expect(venue('KRX', '2026-12-06T23:00:00Z')).toBe('닫힘 · 장전 시간외까지 30분'); // 08:00
    expect(venue('KRX', '2026-12-06T23:40:00Z')).toBe('장전 시간외 · 20분 남음'); // 08:40
    expect(venue('KRX', '2026-12-07T00:47:00Z')).toBe('정규장 · 5시간 43분 남음'); // 09:47
    expect(venue('KRX', '2026-12-07T06:35:00Z')).toBe('닫힘 · 장후 시간외까지 5분'); // 15:35
    expect(venue('KRX', '2026-12-07T08:00:00Z')).toBe('장후 시간외 · 1시간 남음'); // 17:00
    expect(venue('KRX', '2026-12-07T09:00:00Z')).toBe('닫힘 · 장전 시간외까지 14시간 30분'); // 18:00
  });

  it('walks NXT from its pre-market to its after-market', () => {
    expect(venue('NXT', '2026-12-06T23:10:00Z')).toBe('프리마켓 · 40분 남음'); // 08:10
    expect(venue('NXT', '2026-12-06T23:55:00Z')).toBe('닫힘 · 메인마켓까지 5분'); // 08:55
    expect(venue('NXT', '2026-12-07T06:00:00Z')).toBe('메인마켓 · 20분 남음'); // 15:00
    expect(venue('NXT', '2026-12-07T06:25:00Z')).toBe('닫힘 · 애프터마켓까지 15분'); // 15:25
    expect(venue('NXT', '2026-12-07T10:00:00Z')).toBe('애프터마켓 · 1시간 남음'); // 19:00
    expect(venue('NXT', '2026-12-07T11:00:00Z')).toBe('닫힘 · 프리마켓까지 12시간'); // 20:00
  });

  it('follows New York with its daylight saving', () => {
    // Winter: 04:00 New York is 18:00 Seoul.
    expect(venue('NASDAQ', '2026-12-07T09:00:00Z')).toBe('프리마켓 · 5시간 30분 남음');
    expect(venue('NYSE', '2026-12-07T15:00:00Z')).toBe('정규장 · 6시간 남음'); // 10:00 New York
    expect(venue('NYSE', '2026-12-07T22:00:00Z')).toBe('애프터마켓 · 3시간 남음'); // 17:00 New York
    expect(venue('NYSE', '2026-12-08T01:00:00Z')).toBe('닫힘 · 프리마켓까지 8시간'); // 20:00 New York
    // Summer: 09:30 New York is 13:30 UTC.
    expect(venue('NASDAQ', '2027-06-07T13:00:00Z')).toBe('프리마켓 · 30분 남음');
    expect(venue('NASDAQ', '2027-06-07T13:30:00Z')).toBe('정규장 · 6시간 30분 남음');
  });

  it('counts a weekend and a holiday from the tables in days', () => {
    expect(venue('KRX', '2026-12-05T03:00:00Z')).toBe('닫힘 · 장전 시간외까지 1일 20시간'); // Sat noon
    expect(venue('KRX', '2026-12-25T03:00:00Z')).toBe('휴장 · 장전 시간외까지 2일 20시간'); // Christmas, then the weekend
    expect(venue('NYSE', '2026-12-25T15:00:00Z')).toBe('휴장 · 프리마켓까지 2일 18시간');
  });

  it('gives the next change in Seoul time', () => {
    const at = new Date('2026-12-07T00:47:00Z');
    expect(venueStatusWhen(venueStatus('KRX', at), at)).toBe('15:30 정규장 끝');
    expect(venueStatusWhen(venueStatus('NYSE', at), at)).toBe('18:00 프리마켓 시작');
    const friday = new Date('2026-12-04T10:00:00Z');
    expect(venueStatusWhen(venueStatus('KRX', friday), friday)).toBe('12/7(월) 08:30 장전 시간외 시작');
  });
});
