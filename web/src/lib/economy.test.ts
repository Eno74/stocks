import { describe, expect, it } from 'vitest';
import {
  cryptoMarketsOf,
  DEFAULT_CRYPTO_MARKETS,
  economyNamesOf,
  formatCryptoPrice,
  formatEconomyPeriod,
  parseCryptoMarkets,
} from './markets.ts';
import type { EconomyIndicator } from './model.ts';

const ind = (name: string): EconomyIndicator => ({ category: '', name, value: 1, unit: '', period: '2025' });

describe('parseCryptoMarkets', () => {
  it('turns bare symbols into KRW markets and drops duplicates', () => {
    expect(parseCryptoMarkets(' btc, KRW-BTC  btc-eth ')).toEqual({ markets: ['KRW-BTC', 'BTC-ETH'] });
  });

  it('rejects empty, malformed and too long lists', () => {
    expect(parseCryptoMarkets(' , ')).toHaveProperty('error');
    expect(parseCryptoMarkets('EUR-BTC')).toHaveProperty('error');
    expect(parseCryptoMarkets(Array.from({ length: 21 }, (_, i) => `C${i}`).join(','))).toHaveProperty('error');
  });
});

describe('cryptoMarketsOf', () => {
  it('ignores a malformed saved list', () => {
    expect(cryptoMarketsOf({ markets: ['KRW-BTC', 'x'] })).toBe(DEFAULT_CRYPTO_MARKETS);
    expect(cryptoMarketsOf({ markets: ['USDT-BTC'] })).toEqual(['USDT-BTC']);
  });
});

describe('economyNamesOf', () => {
  it('keeps an explicit, possibly empty, pick', () => {
    expect(economyNamesOf({ names: [] }, [ind('한국은행 기준금리')])).toEqual([]);
  });

  it('picks one indicator per default fragment in default order', () => {
    const list = [ind('국고채수익률(3년)'), ind('국고채수익률(5년)'), ind('원/달러 환율(종가)'), ind('한국은행 기준금리')];
    expect(economyNamesOf({}, list)).toEqual(['한국은행 기준금리', '원/달러 환율(종가)', '국고채수익률(3년)']);
  });
});

describe('formatting', () => {
  it('formats ECOS periods', () => {
    expect(formatEconomyPeriod('20251119')).toBe('2025.11.19');
    expect(formatEconomyPeriod('202510')).toBe('2025.10');
    expect(formatEconomyPeriod('2025Q3')).toBe('2025 3분기');
    expect(formatEconomyPeriod('2024')).toBe('2024');
  });

  it('keeps sub-won digits for cheap coins', () => {
    expect(formatCryptoPrice(150_000_000, 'KRW-BTC')).toBe('150,000,000원');
    expect(formatCryptoPrice(0.1234, 'KRW-ABC')).toBe('0.1234원');
    expect(formatCryptoPrice(0.035, 'BTC-ETH')).toBe('0.03500000 BTC');
  });
});
