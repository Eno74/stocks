import { caches } from '../lib/cache.ts';
import { formatIndex } from '../lib/stocks.ts';
import { useCached } from '../lib/useCached.ts';
import { CacheStatus, formatTime } from '../widgets/CacheStatus.tsx';
import { StockChange } from '../widgets/StockChange.tsx';

const ERROR_TEXT = {
  'not-configured': '증권사 Open API가 설정되지 않았습니다.',
  upstream: '가져오지 못했습니다.',
} as const;

const RATE_KRW = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: 2 });

/** Market tab: the five indices and the won-dollar rate. */
export function MarketPanel() {
  const indices = useCached(caches.stocksIndices);
  const portfolio = useCached(caches.stocksPortfolio);
  const usdKrw = portfolio.data?.usdKrw ?? null;

  return (
    <div className="stocks-market">
      {indices.data === null ? (
        <p className="stocks-note">아직 자료를 가져오지 않았습니다.</p>
      ) : (
        <ul className="stocks-index-cards" aria-label="지수">
          {indices.data.map((index) => (
            <li key={index.code} className="stocks-index-card">
              <span className="stocks-name">{index.name}</span>
              {index.error !== null ? (
                <span className="stocks-note">{ERROR_TEXT[index.error]}</span>
              ) : (
                <>
                  <strong className="stocks-index-value">{index.value === null ? '—' : formatIndex(index.value)}</strong>
                  <StockChange change={index.change} rate={index.changeRate} />
                  {index.at !== null && <span className="stocks-sub">{formatTime(Date.parse(index.at))}</span>}
                </>
              )}
            </li>
          ))}
        </ul>
      )}
      {usdKrw !== null && <p className="stocks-usdkrw">원/달러 {RATE_KRW.format(usdKrw)}원</p>}
      <CacheStatus cached={indices} label="지수" />
    </div>
  );
}
