// Labels for the server's per-symbol events (GET /api/stocks/events): schedule rows, the stock tab's
// warning badge, and notes for sources that are not configured or failing.
import type { MarketEvent } from './marketSchedule.ts';
import { daysUntil } from './marketSchedule.ts';
import type { StockEvent, StockEventKind, StockEventSource, StockEventSourceId } from '../lib/model.ts';
import { currencyOf, formatPrice, marketOf } from '../lib/stocks.ts';

const KIND_LABEL: Record<StockEventKind, string> = { earnings: '실적 발표', dividend: '배당 기준일', lockup: '보호예수 해제' };
/** Short form for the warning badge. */
const KIND_SHORT: Record<StockEventKind, string> = { earnings: '실적', dividend: '배당', lockup: '보호예수' };

const SOURCE_LABEL: Record<StockEventSourceId, string> = {
  edgar: 'SEC EDGAR',
  alphavantage: 'Alpha Vantage',
  dart: 'OpenDART',
  datagokr: '한국예탁결제원',
  toss: '토스증권 상장일',
};

/** What each source adds, and the server setting it needs. */
const SOURCE_NEED: Record<StockEventSourceId, { what: string; env: string | null }> = {
  edgar: { what: '미국 실적 예상일', env: null },
  alphavantage: { what: '미국 실적 확정일·배당 기준일', env: 'ALPHAVANTAGE_API_KEY' },
  dart: { what: '국내 실적 예상일', env: 'DART_API_KEY' },
  datagokr: { what: '국내 배당 기준일·보호예수 해제', env: 'DATA_GO_KR_API_KEY' },
  toss: { what: '미국 신규 상장 보호예수 예상일', env: 'TOSS_CLIENT_ID' },
};

const SHORT_DATE = new Intl.DateTimeFormat('ko-KR', { month: 'numeric', day: 'numeric', timeZone: 'UTC' });
const SHARES = new Intl.NumberFormat('ko-KR');

/** Warning badges show events this many days ahead or fewer. */
export const EVENT_WARNING_DAYS = 14;

export function stockEventTitle(e: StockEvent): string {
  return `${e.name} ${KIND_LABEL[e.kind]}${e.estimated ? ' (예상)' : ''}`;
}

export function stockEventDetail(e: StockEvent): string {
  const parts: string[] = [];
  if (e.timing !== null) parts.push(e.timing === 'pre' ? '장 시작 전' : '장 마감 후');
  if (e.amount !== null) parts.push(`주당 ${formatPrice(e.amount, currencyOf(e.symbol))}`);
  if (e.exDate !== null) parts.push(`배당락 ${SHORT_DATE.format(new Date(`${e.exDate}T00:00:00Z`))}`);
  if (e.shares !== null) parts.push(`${SHARES.format(e.shares)}주`);
  if (e.estimated) {
    parts.push(e.source === 'toss' ? '상장 180일 관례로 계산' : '작년 같은 분기 공시로 추정');
  }
  parts.push(SOURCE_LABEL[e.source]);
  if (marketOf(e.symbol) === 'US') parts.push('현지 날짜');
  return parts.join(' · ');
}

/** Schedule rows of the events from `today` through `until`. */
export function stockScheduleEvents(events: readonly StockEvent[], today: string, until: string): MarketEvent[] {
  return events
    .filter((e) => e.date >= today && e.date <= until)
    .map((e) => ({
      id: `${e.source}-${e.symbol}-${e.kind}-${e.date}`,
      date: e.date,
      time: null,
      kind: e.kind,
      category: 'mine',
      region: marketOf(e.symbol),
      title: stockEventTitle(e),
      detail: stockEventDetail(e),
      symbol: e.symbol,
      estimated: e.estimated,
    }));
}

/** The nearest event of `symbol` within EVENT_WARNING_DAYS, as "실적 D-6". */
export function eventWarning(events: readonly StockEvent[], symbol: string, today: string): { label: string; event: StockEvent } | null {
  let best: StockEvent | null = null;
  for (const e of events) {
    const days = daysUntil(today, e.date);
    if (e.symbol !== symbol || days < 0 || days > EVENT_WARNING_DAYS) continue;
    if (best === null || e.date < best.date) best = e;
  }
  if (best === null) return null;
  const days = daysUntil(today, best.date);
  return { label: `${KIND_SHORT[best.kind]} ${days === 0 ? 'D-day' : `D-${days}`}`, event: best };
}

/** One line per source the user should know about: missing key or failed run. */
export function sourceNotes(sources: readonly StockEventSource[]): string[] {
  const notes: string[] = [];
  for (const s of sources) {
    const need = SOURCE_NEED[s.id];
    if (s.status === 'unconfigured') {
      notes.push(`${need.what}: 설정 필요${need.env === null ? '' : ` (서버 ${need.env})`}`);
    } else if (s.status === 'failed') {
      notes.push(`${need.what}: ${SOURCE_LABEL[s.id]}에서 가져오지 못했습니다`);
    }
  }
  return notes;
}

/** KOGL type 2 requires naming the source of the depository data whenever it is shown. */
export function attributionOf(sources: readonly StockEventSource[]): string | null {
  return sources.some((s) => s.id === 'datagokr' && s.status !== 'unconfigured')
    ? '국내 배당·보호예수: 한국예탁결제원 (공공데이터포털, 공공누리 제2유형)'
    : null;
}
