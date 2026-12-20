// Names of the cards each page places, for the move/hide/fold controls and the hidden-cards row
// (a hidden card is not rendered, so its own title is not there to read).
import type { CardKey, GridPageId } from './layoutConfig.ts';

export const CARD_LABELS: { readonly [P in GridPageId]: Readonly<Record<CardKey<P>, string>> } = {
  stocksHomeLead: {
    morning: '아침 요약',
    weather: '시장 날씨',
  },
  stocksHomeRail: {
    watchlist: '관심 종목',
    filings: '새 공시·리포트',
  },
  stocksToday: {
    heatmap: '관심 종목 히트맵',
    alerts: '알림',
    near: '가설 근접',
    upcoming: '다가오는 일정',
    news: '내 종목 뉴스',
  },
  stocksAnalysis: {
    scorecard: '가설 성적표',
    correlation: '관심 종목 상관·실효 분산',
    institutions: '13F 기관 보유',
    returns: '관심 종목 기간 수익률',
    backtest: '등급 백테스트',
    sentiment: '보조 심리 지표',
    theses: '내 투자 가설',
    ranking: '관심 종목 순위',
    economy: '경제 지표 · 한국은행 ECOS',
  },
  stockChart: {
    chart: '차트',
  },
  stockAside: {
    trades: '체결',
    quote: '오늘 시세',
    plans: '가설·알림',
    holders: '기관·내부자',
  },
  stockOverview: {
    grade: '종합 등급',
    range: '1개월 예상 범위',
    events: '이 종목 일정',
  },
  stockEarnings: {
    reaction: '실적 발표 후 주가 반응',
    surprise: '실적 서프라이즈',
    events: '이 종목 일정',
  },
  stockValue: {
    valuation: '멀티플 밴드',
    reports: '증권사 리포트',
    summary: '밸류 요약',
    financials: '재무',
  },
  stockFlows: {
    flow: '수급',
    insiders: '내부자·대주주 거래',
    institutions: '13F 기관 보유',
    options: '옵션 지표',
    foreign: '외국인 보유율',
    lending: '대차잔고',
  },
  stockFilings: {
    disclosures: '공시·실적',
    digest: 'AI 요약',
    news: '뉴스',
  },
  stocksSchedule: { schedule: '일정' },
};
