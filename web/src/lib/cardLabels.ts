// Names of the cards each tab places, for the move/hide/fold controls and the hidden-cards row
// (a hidden card is not rendered, so its own title is not there to read).
import type { CardKey, GridPageId } from './layoutConfig.ts';

export const CARD_LABELS: { readonly [P in GridPageId]: Readonly<Record<CardKey<P>, string>> } = {
  stocksHome: {
    weather: '시장 날씨',
    indices: '지수·환율·금리',
    ranking: '관심 종목 순위',
    heatmap: '관심 종목 히트맵',
    returns: '관심 종목 기간 수익률',
    correlation: '관심 종목 상관·실효 분산',
    institutions: '13F 기관 보유',
    theses: '내 투자 가설',
    scorecard: '가설 성적표',
    backtest: '등급 백테스트',
    economy: '경제 지표 · 한국은행 ECOS',
    upcoming: '다가오는 일정',
    alerts: '디스코드 알림',
    news: '내 종목 뉴스',
    sentiment: '보조 심리 지표',
  },
  stocksDetail: {
    weather: '시장 날씨',
    quote: '시세',
    chart: '차트',
    theses: '투자 가설',
    alerts: '가격 알림',
    disclosures: '공시·실적',
    reaction: '실적 발표 후 주가 반응',
    surprise: '실적 서프라이즈',
    digest: 'AI 요약',
    insiders: '내부자·대주주 거래',
    flow: '수급',
    reports: '증권사 리포트',
    valuation: '멀티플 밴드',
    grade: '종합 등급',
    range: '1개월 예상 범위',
    options: '옵션 지표',
    events: '이 종목 일정',
    news: '뉴스',
  },
  stocksSchedule: { schedule: '일정' },
};
