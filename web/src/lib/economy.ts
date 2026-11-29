import { CRYPTO_MAX_MARKETS, isCryptoMarket } from './api.ts';
import type { EconomyIndicator } from './model.ts';

export const DEFAULT_CRYPTO_MARKETS: readonly string[] = ['KRW-BTC', 'KRW-ETH', 'KRW-XRP'];

/** Markets from widget config; anything else (missing, malformed) falls back to the defaults. */
export function cryptoMarketsOf(config: Record<string, unknown>): readonly string[] {
  const value = config.markets;
  return Array.isArray(value) && value.length > 0 && value.length <= CRYPTO_MAX_MARKETS && value.every(isCryptoMarket)
    ? value
    : DEFAULT_CRYPTO_MARKETS;
}

/**
 * Parses "btc, KRW-ETH" into Upbit codes. A bare symbol means its KRW market.
 * Returns an error message instead when the list is empty, too long or malformed.
 */
export function parseCryptoMarkets(text: string): { markets: string[] } | { error: string } {
  const markets: string[] = [];
  for (const part of text.split(/[\s,]+/)) {
    if (part === '') continue;
    const code = part.toUpperCase();
    const market = code.includes('-') ? code : `KRW-${code}`;
    if (!isCryptoMarket(market)) return { error: `${part}: 마켓 형식이 올바르지 않습니다. (예: BTC, KRW-ETH, BTC-ETH)` };
    if (!markets.includes(market)) markets.push(market);
  }
  if (markets.length === 0) return { error: '마켓을 하나 이상 입력하세요.' };
  if (markets.length > CRYPTO_MAX_MARKETS) return { error: `마켓은 ${CRYPTO_MAX_MARKETS}개까지 넣을 수 있습니다.` };
  return { markets };
}

/** Price in the market's quote currency, with more digits for cheap coins. */
export function formatCryptoPrice(price: number, market: string): string {
  const quote = market.slice(0, market.indexOf('-'));
  const digits = quote === 'BTC' ? 8 : price >= 100 ? 0 : price >= 1 ? 2 : 4;
  const text = price.toLocaleString('ko-KR', { maximumFractionDigits: digits, minimumFractionDigits: quote === 'BTC' ? 8 : 0 });
  return quote === 'KRW' ? `${text}원` : `${text} ${quote}`;
}

/** Name fragments of the indicators shown until the user picks some. */
const DEFAULT_ECONOMY_PICKS: readonly string[] = ['기준금리', '원/달러', '소비자물가지수', '국고채'];

/** Names picked in widget config, or for each default fragment the first indicator whose name contains it. */
export function economyNamesOf(config: Record<string, unknown>, indicators: readonly EconomyIndicator[]): string[] {
  const value = config.names;
  if (Array.isArray(value) && value.every((name) => typeof name === 'string')) return value;
  const names: string[] = [];
  for (const fragment of DEFAULT_ECONOMY_PICKS) {
    const found = indicators.find((i) => i.name.includes(fragment) && !names.includes(i.name));
    if (found !== undefined) names.push(found.name);
  }
  return names;
}

/** 20251119 → 2025.11.19, 202510 → 2025.10, 2025Q3 → 2025 3분기, anything else as given. */
export function formatEconomyPeriod(period: string): string {
  let m = /^(\d{4})(\d{2})(\d{2})$/.exec(period);
  if (m !== null) return `${m[1]}.${m[2]}.${m[3]}`;
  m = /^(\d{4})(\d{2})$/.exec(period);
  if (m !== null) return `${m[1]}.${m[2]}`;
  m = /^(\d{4})Q([1-4])$/.exec(period);
  if (m !== null) return `${m[1]} ${m[2]}분기`;
  return period;
}

export function formatEconomyValue(indicator: EconomyIndicator): string {
  if (indicator.value === null) return '—';
  const text = indicator.value.toLocaleString('ko-KR', { maximumFractionDigits: 2 });
  return indicator.unit === '' ? text : `${text} ${indicator.unit}`;
}
