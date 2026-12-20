import { useId } from 'react';
import { stocksHash } from '../lib/route.ts';
import { Change, Num } from '../ui/Figure.tsx';
import { OPINION_LABELS, targetGap } from './consensus.ts';
import { disclosureKindLabel, filingTime } from './disclosures.ts';
import { digestEmptyText } from './FilingDigestCard.tsx';
import {
  barMove,
  digestCovering,
  FEED_KIND_LABELS,
  type FeedItem,
  priceWindow,
} from './filingFeed.ts';
import type {
  ConsensusChange,
  StockCandle,
  StockConsensus,
  StockCurrency,
  StockFilingDigest,
  StockFilingDigests,
  StockThesis,
} from './model.ts';
import { plainPrice } from './StockHead.tsx';
import { currencyOf, formatPrice, formatRate, toneOf } from './stocks.ts';
import { daysLeftText, marketToday, THESIS_DIRECTION_LABELS, thesisDaysLeft, thesisGap } from './theses.ts';

/** What one source of the reader holds: null while it loads. */
export type Loaded<T> = { data: T } | { error: string } | null;

const SOURCE_NAMES = { dart: 'DART 전자공시', edgar: 'SEC EDGAR', alphavantage: 'Alpha Vantage' } as const;

/** "12월 18일" from 2026-12-18. */
export function monthDay(date: string): string {
  return `${Number(date.slice(5, 7))}월 ${Number(date.slice(8, 10))}일`;
}

/** "14:20" in Seoul. */
export function seoulTime(at: string): string {
  return new Date(at).toLocaleTimeString('ko-KR', { timeZone: 'Asia/Seoul', hour: '2-digit', minute: '2-digit', hour12: false });
}

/** Where an entry came from: "DART 전자공시 · 수시", "가상증권", "누리일보". */
export function itemSource(item: FeedItem): string {
  if (item.filing !== null) {
    const form = item.filing.form === '' ? '' : ` ${item.filing.form}`;
    return `${SOURCE_NAMES[item.filing.source]}${form} · ${disclosureKindLabel(item.filing.kind)}`;
  }
  if (item.news !== null) return item.news.press;
  return item.broker ?? '증권사 평균';
}

/** "12월 18일 14:20" with the time the source gives (New York for EDGAR, Seoul for news). */
function itemWhen(item: FeedItem): string {
  const time = item.filing !== null ? filingTime(item.filing) : item.news !== null ? seoulTime(item.news.at) : null;
  return time === null ? monthDay(item.date) : `${monthDay(item.date)} ${time}`;
}

interface Props {
  item: FeedItem;
  name: string;
  /** The symbol's other filings and reports, marked on the price line. */
  related: readonly FeedItem[];
  digests: Loaded<StockFilingDigests>;
  candles: Loaded<StockCandle[]>;
  consensus: Loaded<StockConsensus>;
  theses: Loaded<StockThesis[]>;
  /** The newest quote of the symbol, when the watchlist has one. */
  price: number | null;
  tracked: boolean;
  onChartAt(symbol: string, date: string): void;
  onBack(): void;
}

/**
 * The reading pane of the 공시·리포트 tab: where an entry came from and its title, the original, its AI
 * summary (or the moves of a report), the owner's theses on the symbol, then the price around it and the
 * brokers' targets.
 */
export function FilingReader({ item, name, related, digests, candles, consensus, theses, price, tracked, onChartAt, onBack }: Props) {
  const titleId = useId();
  const currency = currencyOf(item.symbol);
  const lastClose = candles !== null && 'data' in candles ? candles.data.at(-1)?.close ?? null : null;
  return (
    <article className="filings-reader" aria-labelledby={titleId}>
      <button type="button" className="pill pill-quiet filings-back" onClick={onBack}>
        <svg viewBox="0 0 14 14" aria-hidden="true"><path d="M8.5 3 4.5 7l4 4" fill="none" stroke="currentColor" strokeWidth="1.5" /></svg>
        목록
      </button>
      <p className="filings-crumb">
        <span className="filings-tag">{FEED_KIND_LABELS[item.kind]}</span>
        <a href={stocksHash('stock', item.symbol)}>{name}</a>
        <span>{itemSource(item)}</span>
        <span>{itemWhen(item)}</span>
      </p>
      <h2 id={titleId} className="filings-title">{item.title}</h2>
      <div className="filings-acts">
        {item.filing?.url != null && (
          <a className="pill" href={item.filing.url} target="_blank" rel="noopener noreferrer">원문 열기</a>
        )}
        {item.news !== null && (
          // KIS gives no article URL, so the title searches Google News for it.
          <a className="pill" href={`https://www.google.com/search?tbm=nws&q=${encodeURIComponent(item.news.title)}`}
            target="_blank" rel="noopener noreferrer">Google 뉴스에서 찾기</a>
        )}
        <button type="button" className="pill" onClick={() => onChartAt(item.symbol, item.date)}>차트에서 이 날짜 보기</button>
        {(item.kind === 'report' || item.kind === 'consensus') && (
          <a className="pill pill-quiet" href={stocksHash('stock', item.symbol, 'filings')}>종목의 증권사 리포트 카드</a>
        )}
      </div>
      <div className="filings-doc">
        <div className="filings-doc-main">
          {item.changes.length > 0 && <Moves changes={item.changes} currency={currency} />}
          {item.news !== null && (
            <p className="filings-note">한국투자증권 Open API는 뉴스의 제목·언론사·시각만 줍니다. 본문은 Google 뉴스에서 찾아 읽습니다.</p>
          )}
          <Summary item={item} digests={digests} />
          <ThesisCheck symbol={item.symbol} theses={theses} />
        </div>
        <div className="filings-doc-side">
          <PriceAround item={item} related={related} candles={candles} />
          <Targets item={item} consensus={consensus} price={price ?? lastClose} tracked={tracked} />
        </div>
      </div>
    </article>
  );
}

const ARROW = { up: '▲', down: '▼' } as const;

/** The moves of a report or the consensus, one per line. */
function Moves({ changes, currency }: { changes: readonly ConsensusChange[]; currency: StockCurrency }) {
  const value = (change: ConsensusChange, side: 'from' | 'to') =>
    change.field === 'opinion' ? OPINION_LABELS[change[side]] : formatPrice(change[side], currency);
  const label = (change: ConsensusChange) =>
    change.field === 'opinion' ? (change.broker === null ? '컨센서스 의견' : '투자의견')
      : change.field === 'eps' ? '12개월 EPS 추정치' : change.broker === null ? '평균 목표주가' : '목표주가';
  return (
    <dl className="filings-moves">
      {changes.map((change) => (
        <div key={change.field}>
          <dt>{label(change)}</dt>
          <dd>
            <span className="filings-from">{value(change, 'from')}</span>
            <span className={`stock-${change.direction}`} aria-hidden="true">{ARROW[change.direction]}</span>
            <strong>{value(change, 'to')}</strong>
          </dd>
        </div>
      ))}
    </dl>
  );
}

/** The AI summary that read this filing; for a report or a headline, the symbol's newest one. */
function Summary({ item, digests }: { item: FeedItem; digests: Loaded<StockFilingDigests> }) {
  const headingId = useId();
  const own = item.filing !== null;
  const data = digests !== null && 'data' in digests ? digests.data : null;
  const digest: StockFilingDigest | null = data === null ? null : own ? digestCovering(data.items, item.filing?.id ?? '') : data.items[0] ?? null;
  return (
    <section className="filings-summary" aria-labelledby={headingId}>
      <h3 id={headingId} className="filings-by">
        <span>{own ? '자동 요약' : '이 종목의 최근 자동 요약'}</span>
        {digest !== null && <span>{monthDay(digest.date)} 아침, 공시 제목 {digest.filings.length}건으로 만듦</span>}
      </h3>
      {digests === null ? (
        <p className="filings-note">요약을 불러오는 중입니다…</p>
      ) : 'error' in digests ? (
        <p className="filings-note" role="alert">요약을 가져오지 못함{digests.error === '' ? '' : ` (${digests.error})`}</p>
      ) : digest !== null ? (
        <>
          {digest.lines.map((line) => <p key={line}>{line}</p>)}
          {!own && digest.filings.length > 0 && (
            <p className="filings-note">읽은 공시: {digest.filings.map((f) => f.title).join(', ')}</p>
          )}
        </>
      ) : (
        <p className="filings-note">
          {own && (digests.data.items.length > 0 || (digests.data.covered && digests.data.status === 'ok'))
            ? '이 공시를 읽은 요약이 아직 없습니다. 새 공시는 다음 날 아침에 요약합니다.'
            : digestEmptyText(item.symbol, digests.data)}
        </p>
      )}
      <p className="stocks-source-note">
        DeepSeek이 공시의 날짜·유형·제목만 보고 쓴 요약입니다. 본문은 읽지 않아 틀리거나 빠진 내용이 있을 수 있으니 원문을 확인하세요 · 투자 권유가 아닙니다
      </p>
    </section>
  );
}

/** The owner's open theses on the symbol, to hold the entry against. */
function ThesisCheck({ symbol, theses }: { symbol: string; theses: Loaded<StockThesis[]> }) {
  const headingId = useId();
  const mine = theses !== null && 'data' in theses ? theses.data.filter((t) => t.symbol === symbol) : [];
  const open = mine.filter((t) => t.status === 'open');
  const now = new Date();
  return (
    <section className="filings-theses" aria-labelledby={headingId}>
      <h3 id={headingId}>내 가설과 맞춰 보기</h3>
      {theses === null ? (
        <p className="filings-note">가설을 불러오는 중입니다…</p>
      ) : 'error' in theses ? (
        <p className="filings-note" role="alert">가설을 가져오지 못함{theses.error === '' ? '' : ` (${theses.error})`}</p>
      ) : open.length === 0 ? (
        <p className="filings-note">
          이 종목에 진행 중인 가설이 없습니다{mine.length > open.length ? ` (지난 가설 ${mine.length - open.length}건)` : ''}.
        </p>
      ) : (
        <ul>
          {open.map((t) => {
            const gap = thesisGap(t);
            return (
              <li key={t.id} className="filings-thesis-item">
                <p className="filings-thesis">
                  <strong>{THESIS_DIRECTION_LABELS[t.direction]}, 목표 {formatPrice(t.targetPrice, t.currency)}</strong>
                  <span className="filings-thesis-fact">{monthDay(t.deadline)}까지 · 남은 기간 {daysLeftText(thesisDaysLeft(t, now))}</span>
                  {gap !== null && (
                    <span className="filings-thesis-fact">목표까지 <span className={`stock-${toneOf(gap)}`}>{formatRate(gap * 100)}</span></span>
                  )}
                </p>
                {t.note !== '' && <p className="filings-thesis-note">{t.note}</p>}
              </li>
            );
          })}
        </ul>
      )}
      <a className="filings-more" href={stocksHash('stock', symbol)}>종목 화면의 가설·알림</a>
    </section>
  );
}

const CHART = { width: 300, height: 120, top: 18, bottom: 100, left: 4, right: 296 };

/** The daily closes around the entry, the entry and the symbol's other filings and reports marked. */
function PriceAround({ item, related, candles }: { item: FeedItem; related: readonly FeedItem[]; candles: Loaded<StockCandle[]> }) {
  const headingId = useId();
  const heading = <h3 id={headingId}>{FEED_KIND_LABELS[item.kind]} 전후 주가</h3>;
  if (candles === null || 'error' in candles) {
    return (
      <section aria-labelledby={headingId}>
        {heading}
        <p className="filings-note" role={candles === null ? undefined : 'alert'}>
          {candles === null ? '일봉을 불러오는 중입니다…' : `일봉을 가져오지 못함${candles.error === '' ? '' : ` (${candles.error})`}`}
        </p>
      </section>
    );
  }
  const { bars, at } = priceWindow(candles.data, item.date);
  if (bars.length < 2) {
    return <section aria-labelledby={headingId}>{heading}<p className="filings-note">저장된 일봉이 없습니다.</p></section>;
  }
  const closes = bars.map((b) => b.close);
  const low = Math.min(...closes);
  const high = Math.max(...closes);
  const x = (i: number) => CHART.left + (i / (bars.length - 1)) * (CHART.right - CHART.left);
  const y = (v: number) => (high === low ? (CHART.top + CHART.bottom) / 2 : CHART.bottom - ((v - low) / (high - low)) * (CHART.bottom - CHART.top));
  const others = related
    .filter((r) => r.key !== item.key && r.date >= (bars[0]?.date ?? '') && r.date <= (bars.at(-1)?.date ?? ''))
    .map((r) => ({ item: r, index: bars.findIndex((b) => b.date >= r.date) }))
    .filter((r) => r.index >= 0);
  const move = at === null ? null : barMove(bars, at);
  // Today's bar is still moving: its volume is not a day's yet.
  const live = move !== null && move.date === marketToday(item.symbol, new Date());
  const markX = at === null ? null : x(at);
  const first = bars[0]?.date ?? '';
  const last = bars.at(-1)?.date ?? '';
  const short = (date: string) => `${Number(date.slice(5, 7))}.${Number(date.slice(8, 10))}`;
  return (
    <section aria-labelledby={headingId}>
      {heading}
      <svg className="filings-price" viewBox={`0 0 ${CHART.width} ${CHART.height}`} role="img"
        aria-label={`${short(first)}부터 ${short(last)}까지 종가와 이 ${FEED_KIND_LABELS[item.kind]}의 날짜`}>
        {others.map((o) => (
          <line key={o.item.key} x1={x(o.index)} x2={x(o.index)} y1={CHART.top - 6} y2={CHART.bottom + 2} className="filings-price-other">
            <title>{`${FEED_KIND_LABELS[o.item.kind]} ${short(o.item.date)} ${o.item.title}`}</title>
          </line>
        ))}
        <polyline className="filings-price-line" points={bars.map((b, i) => `${x(i).toFixed(1)},${y(b.close).toFixed(1)}`).join(' ')} />
        {markX !== null && at !== null && (
          <>
            <line x1={markX} x2={markX} y1={CHART.top - 6} y2={CHART.bottom + 2} className="filings-price-mark" />
            <circle cx={markX} cy={y(bars[at]?.close ?? 0)} r="3.5" className="filings-price-dot" />
            <text x={markX + (markX > CHART.width / 2 ? -4 : 4)} y={CHART.top - 8} textAnchor={markX > CHART.width / 2 ? 'end' : 'start'}
              className="filings-price-label">
              이 {FEED_KIND_LABELS[item.kind]}
            </text>
          </>
        )}
        <text x={CHART.left} y={CHART.height - 2} className="filings-price-axis">{short(first)}</text>
        <text x={CHART.right} y={CHART.height - 2} textAnchor="end" className="filings-price-axis">{short(last)}</text>
      </svg>
      <p className="filings-note">
        {move === null ? (
          at === null ? '이 날의 종가는 아직 없습니다.' : '앞선 종가가 없어 등락을 셀 수 없습니다.'
        ) : (
          <>
            {live ? '오늘 지금까지' : `${move.date === item.date ? '그날' : `다음 거래일 ${monthDay(move.date)}`} 종가`}{' '}
            <Change value={move.change} />
            {live ? '입니다.' : `${move.volumeRatio === null ? '' : `, 거래량은 20일 평균의 ${move.volumeRatio.toFixed(1)}배`}였습니다.`}
          </>
        )}
        {others.length > 0 && ' 점선은 같은 기간의 다른 공시·리포트입니다.'}
      </p>
    </section>
  );
}

/** The brokers' targets: the mean against the price, then each broker's newest; a report's broker shows its move. */
function Targets({ item, consensus, price, tracked }: { item: FeedItem; consensus: Loaded<StockConsensus>; price: number | null; tracked: boolean }) {
  const headingId = useId();
  const data = consensus !== null && 'data' in consensus ? consensus.data : null;
  const latest = data?.latest ?? null;
  const brokers = (latest?.brokers ?? [])
    .filter((b) => b.targetPrice !== null)
    .sort((a, b) => (b.reportDate ?? '').localeCompare(a.reportDate ?? ''));
  const moved = item.kind === 'report' ? item.changes.find((c) => c.field === 'target') : undefined;
  const currency = data?.currency ?? currencyOf(item.symbol);
  const gap = targetGap(latest?.targetPrice ?? null, price);
  return (
    <section aria-labelledby={headingId}>
      <h3 id={headingId}>증권사 목표가</h3>
      {consensus === null ? (
        <p className="filings-note">불러오는 중입니다…</p>
      ) : 'error' in consensus ? (
        <p className="filings-note" role="alert">{consensus.error}</p>
      ) : !consensus.data.configured ? (
        <p className="filings-note">투자의견·목표주가를 주는 한국투자증권 Open API 키가 서버에 없습니다.</p>
      ) : !consensus.data.covered ? (
        <p className="filings-note">국내 상장 종목만 증권사 목표가를 모읍니다.</p>
      ) : latest === null || brokers.length === 0 ? (
        <p className="filings-note">
          {!tracked ? '관심 종목의 리포트만 모읍니다.' : latest === null ? '아직 모은 자료가 없습니다. 매일 오전 8시에 모읍니다.' : '최근 6개월 동안 나온 증권사 리포트가 없습니다.'}
        </p>
      ) : (
        <>
          {latest.targetPrice !== null && (
            <p className="filings-target">
              <Num text={plainPrice(latest.targetPrice, currency)} unit={currency === 'KRW' ? '원' : undefined} />
              <span>평균{gap === null ? '' : ', 현재가보다 '}{gap !== null && <Change value={gap} />}</span>
            </p>
          )}
          <table className="filings-targets">
            <thead>
              <tr><th scope="col">증권사</th><th scope="col">의견</th><th scope="col" className="is-num">목표가</th></tr>
            </thead>
            <tbody>
              {brokers.map((b) => {
                const mine = moved !== undefined && moved.broker === b.broker && moved.field === 'target' ? moved : null;
                return (
                  <tr key={b.broker} className={item.broker === b.broker ? 'is-current' : undefined}>
                    <td>{b.broker}{b.reportDate !== null && <span className="filings-sub">{b.reportDate.slice(5).replace('-', '.')}</span>}</td>
                    <td>{b.opinion === null ? '—' : OPINION_LABELS[b.opinion]}</td>
                    <td className="is-num">
                      {mine !== null && <span className="filings-from">{formatPrice(mine.from, currency)}</span>}
                      <span className={mine === null ? undefined : `stock-${mine.direction}`}>{formatPrice(b.targetPrice ?? 0, currency)}</span>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
          <p className="filings-note">{monthDay(latest.date)} 기준, 증권사마다 최신 리포트 · 종목 화면의 증권사 리포트 카드와 같은 자료입니다.</p>
        </>
      )}
    </section>
  );
}
