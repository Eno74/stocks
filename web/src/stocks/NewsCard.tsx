import { useEffect, useState } from 'react';
import { getStockNews } from './api.ts';
import { caches } from '../lib/cache.ts';
import type { StockNewsList } from './model.ts';
import { useCached } from '../lib/useCached.ts';
import { formatTime } from '../ui/CacheStatus.tsx';
import { Card, CardState } from '../ui/Card.tsx';

type State =
  | { key: string; kind: 'done'; data: StockNewsList }
  | { key: string; kind: 'failed'; message: string };

/** "15:21" today, "11/20 14:29" before. */
function newsTime(at: string): string {
  const d = new Date(at);
  const time = d.toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', hour12: false });
  return d.toDateString() === new Date().toDateString() ? time : `${d.getMonth() + 1}/${d.getDate()} ${time}`;
}

/** The feed's time column: "07:42" today, "어제", or "12/19" before. */
function feedTime(at: string): string {
  const d = new Date(at);
  const now = new Date();
  if (d.toDateString() === now.toDateString()) return d.toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', hour12: false });
  const yesterday = new Date(now);
  yesterday.setDate(now.getDate() - 1);
  return d.toDateString() === yesterday.toDateString() ? '어제' : `${d.getMonth() + 1}/${d.getDate()}`;
}

/**
 * KIS headlines: of one symbol (stock tab) or of every tracked symbol (home). Titles, press and time
 * only: KIS gives no article link. The server fetches in the background when its copy is older than
 * 30 minutes, so the card reads again on every market refresh tick. `feed` (home) sets the time in a
 * column of its own before each title.
 */
export function NewsCard({ symbol, title, limit, feed = false }: { symbol?: string; title: string; limit?: number; feed?: boolean }) {
  const [state, setState] = useState<State | null>(null);
  const tick = useCached(caches.stocksIndices).fetchedAt;
  const key = symbol ?? '';

  useEffect(() => {
    void tick;
    let current = true;
    getStockNews(key === '' ? undefined : key).then(
      (data) => { if (current) setState({ key, kind: 'done', data }); },
      (err: unknown) => {
        if (current) setState({ key, kind: 'failed', message: err instanceof Error ? err.message : '뉴스를 가져오지 못했습니다.' });
      },
    );
    return () => { current = false; };
  }, [key, tick]);

  const own = state?.key === key ? state : null;
  const data = own?.kind === 'done' ? own.data : null;

  return (
    <Card
      title={title}
      className="stocks-news"
      meta={data?.fetchedAt == null ? undefined : <span className="stocks-sub">{formatTime(Date.parse(data.fetchedAt))} 수집</span>}
      summary={data === null || !data.tracked ? undefined : `${data.items.length}건`}
    >
      {own === null ? (
        <CardState kind="loading">불러오는 중입니다…</CardState>
      ) : own.kind === 'failed' ? (
        <CardState kind="error">{own.message}</CardState>
      ) : !own.data.configured ? (
        <p className="card-note">뉴스 제목을 주는 한국투자증권 Open API 키가 서버에 없습니다.</p>
      ) : !own.data.tracked ? (
        <CardState kind="empty">관심 종목의 뉴스만 모읍니다. 관심 종목에 추가하면 보입니다.</CardState>
      ) : own.data.items.length === 0 ? (
        <CardState kind="empty">
          {own.data.fetchedAt === null ? '뉴스를 모으는 중입니다. 잠시 뒤 다시 읽습니다.' : '최근 14일 동안 나온 뉴스가 없습니다.'}
        </CardState>
      ) : (
        <>
          <ul className={feed ? 'news-feed' : 'stocks-news-list'}>
            {own.data.items.slice(0, limit).map((item) => feed ? (
              <li key={`${item.symbol}|${item.id}`} className="news-item">
                <time className="news-feed-time" dateTime={item.at}>{feedTime(item.at)}</time>
                <span>
                  <a className="news-feed-title" href={`https://www.google.com/search?tbm=nws&q=${encodeURIComponent(item.title)}`} target="_blank" rel="noopener noreferrer">
                    {item.title}
                  </a>
                  <span className="news-feed-source">{item.press}, {item.name}</span>
                </span>
              </li>
            ) : (
              <li key={`${item.symbol}|${item.id}`}>
                {/* KIS gives no article URL, so the title searches Google News for it. */}
                <a
                  className="stocks-news-title"
                  href={`https://www.google.com/search?tbm=nws&q=${encodeURIComponent(item.title)}`}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  {item.title}
                </a>
                <span className="stocks-sub">
                  {symbol === undefined && <span className="stocks-news-name">{item.name}</span>}
                  {item.press} · {newsTime(item.at)}
                </span>
              </li>
            ))}
          </ul>
          {limit !== undefined && own.data.items.length > limit && (
            <p className="stocks-sub">외 {own.data.items.length - limit}건 · 종목 탭의 뉴스에서 종목별로 봅니다</p>
          )}
        </>
      )}
      <p className="stocks-source-note">한국투자증권 Open API 뉴스 제목 · 제목을 누르면 Google 뉴스에서 검색합니다</p>
    </Card>
  );
}
