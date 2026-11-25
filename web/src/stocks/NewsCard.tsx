import { useEffect, useState } from 'react';
import { getStockNews } from './api.ts';
import { caches } from '../lib/cache.ts';
import type { StockNewsList } from './model.ts';
import { useCached } from '../lib/useCached.ts';
import { formatTime } from '../widgets/CacheStatus.tsx';
import { Card, CardState } from '../widgets/Card.tsx';

type State =
  | { key: string; kind: 'done'; data: StockNewsList }
  | { key: string; kind: 'failed'; message: string };

/** "15:21" today, "11/20 14:29" before. */
function newsTime(at: string): string {
  const d = new Date(at);
  const time = d.toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', hour12: false });
  return d.toDateString() === new Date().toDateString() ? time : `${d.getMonth() + 1}/${d.getDate()} ${time}`;
}

/**
 * KIS headlines: of one symbol (stock tab) or of every tracked symbol (home). Titles, press and time
 * only: KIS gives no article link. The server fetches in the background when its copy is older than
 * 30 minutes, so the card reads again on every market refresh tick.
 */
export function NewsCard({ symbol, title }: { symbol?: string; title: string }) {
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
      actions={data?.fetchedAt == null ? undefined : <span className="stocks-sub">{formatTime(Date.parse(data.fetchedAt))} 수집</span>}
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
        <ul className="stocks-news-list">
          {own.data.items.map((item) => (
            <li key={`${item.symbol}|${item.id}`}>
              {/* KIS gives no article URL, so the title searches Naver news for it. */}
              <a
                className="stocks-news-title"
                href={`https://search.naver.com/search.naver?where=news&query=${encodeURIComponent(item.title)}`}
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
      )}
      <p className="stocks-source-note">한국투자증권 Open API 뉴스 제목 · 제목을 누르면 네이버 뉴스에서 검색합니다</p>
    </Card>
  );
}
