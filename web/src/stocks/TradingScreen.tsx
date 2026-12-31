import { Fragment, type ReactNode, useEffect, useId, useRef, useState } from 'react';
import { Grid } from '../layout/Grid.tsx';
import { PageTabPanel, PageTabs } from '../layout/PageTabs.tsx';
import {
  formatFixed,
  formatKrw,
  formatLargeAmount,
  formatPointChange,
  formatSigned,
  formatUsd,
  MINUS,
  MISSING,
  toneAt,
} from '../lib/format.ts';
import { openScreen, useEntryState } from '../lib/historyEntry.ts';
import type {
  TradingAccount,
  TradingAuditEntry,
  TradingBar,
  TradingBenchmark,
  TradingBookPlan,
  TradingBookRecord,
  TradingComparison,
  TradingCurve,
  TradingDividend,
  TradingHolding,
  TradingIntent,
  TradingLog,
  TradingPerformance,
  TradingSleeve,
  TradingStatus,
} from '../lib/model.ts';
import { type TradingSub, tradingHash } from '../lib/route.ts';
import {
  ACTOR_LABEL,
  getTradingAccount,
  getTradingLog,
  getTradingPerformance,
  HALT_LABEL,
  modeLabel,
  reasonLabel,
  type TradingAccountRead,
  useTradingStatus,
} from '../lib/trading.ts';
import { Card, CardState } from '../ui/Card.tsx';
import { getMarketLevels } from './api.ts';
import { MarketLevelCard } from './MarketLevelCard.tsx';
import { type AccountRow, accountGroups, accountTotal, sharesText } from './realAccount.ts';
import { AnalysisLink, StockLink } from './StockLink.tsx';
import { symbolText, useStockNames } from './stockNames.ts';
import { UniverseCard } from './UniverseCard.tsx';
import {
  accountEquity,
  auditText,
  barText,
  bookRules,
  booksLines,
  COMMON_GUARDS,
  comparisonVerdict,
  curveStats,
  filterIntents,
  intentOutcome,
  type LogFilter,
  logSpan,
  OUTCOME_LABEL,
  type Outcome,
  percentText,
  premiumText,
  priceText,
  seoulTime,
  sleeveWeights,
  STRATEGY_HELP,
  strategyLabel,
  timeline,
  verdictText,
  yardstick,
} from './tradingReport.ts';

const TABS: readonly { id: TradingSub; label: string }[] = [
  { id: 'account', label: '계좌·보유' },
  { id: 'strategy', label: '전략' },
  { id: 'orders', label: '주문 내역·로그' },
];

/** A signed amount of won in its direction's colour: +4,800원, −900원; null is "—". */
export function Won({ value }: { value: number | null }) {
  return <span className={`num stock-${toneAt(value, 0)}`}>{value === null ? MISSING : `${formatSigned(value, 0)}원`}</span>;
}

/** A signed rate (a fraction) as a percentage in its direction's colour. */
export function Rate({ value }: { value: number | null }) {
  return <span className={`num stock-${toneAt(value === null ? null : value * 100, 2)}`}>
    {value === null ? MISSING : `${formatSigned(value * 100, 2)}%`}
  </span>;
}

const won = (value: number | null) => (value === null ? MISSING : formatKrw(value));

/**
 * The screens of the auto-trading record (docs/trading.md 8 '화면 API'), each its own hash that the
 * market strip links: the account and each sleeve's holdings, the strategies against holding the S&P 500
 * ETF, and the order log. They read the ledger through the server; nothing here orders.
 */
export function TradingScreen({ sub }: { sub: TradingSub }) {
  const { status, error } = useTradingStatus();
  const equity = status === null ? null : accountEquity(status);
  const notes: Record<TradingSub, string> = {
    account: equity === null ? '' : `자산 ${formatLargeAmount(equity, 'KRW')}`,
    strategy: status === null ? '' : `묶음 ${status.sleeves.length}개`,
    orders: status === null ? '' : `오늘 ${status.account.ordersToday}건`,
  };
  return (
    <>
      <div className="stocks-subtabs-row">
        <PageTabs
          name="trading-sub"
          label="자동투자 화면"
          className="stocks-subtabs"
          current={sub}
          tabs={TABS.map((t) => ({ ...t, hash: tradingHash(t.id), note: <small className="page-tab-note">{notes[t.id]}</small> }))}
        />
      </div>
      <PageTabPanel name="trading-sub" current={sub}>
        {status === null ? (
          <Card title="자동투자">
            {error === null ? <CardState kind="loading">상태를 읽는 중입니다…</CardState> : <CardState kind="error">{error}</CardState>}
          </Card>
        ) : sub === 'account' ? (
          <AccountView status={status} />
        ) : sub === 'strategy' ? (
          <StrategyView status={status} />
        ) : (
          <OrdersView status={status} />
        )}
      </PageTabPanel>
    </>
  );
}

/** "페이퍼 · 실주문 잠김 · 정상 · 시세 12. 21. 14:03": what every screen reads from. */
function stateMeta(status: TradingStatus): string {
  return [modeLabel(status), HALT_LABEL[status.halt], status.quotesAt === null ? '시세 없음' : `시세 ${seoulTime(status.quotesAt)}`]
    .join(' · ');
}

// ---- 계좌·보유 ----

function AccountView({ status }: { status: TradingStatus }) {
  const a = status.account;
  const equity = accountEquity(status);
  const empty = status.sleeves.length === 0;
  const names = useStockNames([...status.sleeves.flatMap((s) => s.holdings.map((h) => h.symbol)),
    ...status.sp500.parts.map((p) => p.symbol)]);
  return (
    <Grid rows={[
      [{ size: 'F', cards: { real: <RealAccountCard /> } }],
      [{ size: 'F', cards: {
        account: (
          <Card title="자동투자 장부 합계" meta={stateMeta(status)} summary={equity === null ? undefined : formatKrw(equity)}>
            {empty && !status.running ? (
              <CardState kind="empty">이 서버에서 자동투자가 꺼져 있고 원장에 체결이 없습니다.</CardState>
            ) : (
              <>
                <dl className="stocks-stats trading-stats">
                  <div><dt>평가 자산</dt><dd>{won(equity)}</dd></div>
                  <div><dt>현금</dt><dd>{won(a.cash)}</dd></div>
                  <div><dt>보유 평가액</dt><dd>{won(a.value)}</dd></div>
                  <div><dt>평가 손익</dt><dd><Won value={a.unrealized} /></dd></div>
                  <div><dt>실현 손익</dt><dd><Won value={a.realized} /></dd></div>
                  <div><dt>분배금(세후)</dt><dd>{won(a.dividends)}</dd></div>
                  <div><dt>오늘 손익</dt><dd><Won value={a.dayPnl} /></dd></div>
                  <div><dt>고점 대비 손실</dt><dd>{a.drawdown === null ? MISSING : formatKrw(a.drawdown)}</dd></div>
                  <div>
                    <dt>S&amp;P 500 합산 노출</dt>
                    <dd>
                      {status.sp500.weight === null ? MISSING : percentText(status.sp500.weight)}
                      <span className="stocks-stat-why">
                        {status.sp500.parts.length === 0
                          ? '든 종목 없음'
                          : status.sp500.parts.map((p, i) => (
                            <Fragment key={p.symbol}>
                              {i === 0 ? '' : ' · '}<StockLink symbol={p.symbol} names={names} />
                              {`${p.index === 'S&P 500' ? '' : ` ${p.index}`} ${p.weight === null ? MISSING : percentText(p.weight)}`}
                            </Fragment>
                          ))}
                      </span>
                    </dd>
                  </div>
                </dl>
                <p className="stocks-sub trading-foot">
                  운용 자금 {won(a.capital)}. 현금은 자금과 실현 손익(분배금 포함)에서 보유 원가를 뺀 값입니다. 분배금은 배당락일 전에
                  든 수량으로 지급 추정일(배당락일 뒤 세 번째 거래일)에 넣고 원천징수(국내 15.4%·미국 15%)를 뺍니다. 수수료와 매매
                  세금은 아직 0원으로 봅니다(페이퍼).
                </p>
              </>
            )}
          </Card>
        ),
      } }],
      [{ size: 'F', cards: {
        holdings: (
          <Card title="묶음별 보유" meta={`묶음 ${status.sleeves.length}개`}>
            {empty ? (
              <CardState kind="empty">아직 묶음이 없습니다. 엔진이 묶음 설정으로 뜨면 묶음마다 자금과 보유가 여기에 보입니다.</CardState>
            ) : (
              <>
                {status.sleeves.map((s) => <SleeveHoldings key={s.id} sleeve={s} names={names} />)}
                <p className="stocks-sub trading-foot">
                  괴리율은 ETF 시장가와 장중 iNAV(장 밖에서는 최근 NAV)의 차이로, 엔진이 10분마다 한국투자증권에서 읽습니다. 기록만 하고
                  주문 판단에는 쓰지 않으며, 장중에 경고 기준(기본 국내형 ±1%·해외형 ±2%)을 넘으면 거래 채널에 알립니다.
                </p>
              </>
            )}
          </Card>
        ),
      } }],
    ]} />
  );
}

// ---- 토스 실제 계좌 ----

const ACCOUNT_PERIOD_MS = 60_000;

/** The real account, read now and every minute while the page is shown; null until the first answer. */
function useTradingAccount(): { read: TradingAccountRead } | { error: string } | null {
  const [state, setState] = useState<{ read: TradingAccountRead } | { error: string } | null>(null);
  useEffect(() => {
    let current = true;
    const load = () => {
      if (document.hidden) return;
      getTradingAccount().then(
        (read) => { if (current) setState({ read }); },
        (err: unknown) => { if (current) setState({ error: err instanceof Error ? err.message : '토스에서 잔고를 읽지 못했습니다.' }); },
      );
    };
    load();
    const timer = window.setInterval(load, ACCOUNT_PERIOD_MS);
    return () => {
      current = false;
      window.clearInterval(timer);
    };
  }, []);
  return state;
}

const ACCOUNT_MISSING: Record<'keys' | 'account', string> = {
  keys: '이 서버에 토스 키가 없어 실제 계좌를 읽지 않습니다. 서버 환경변수에 토스 키를 넣으면 여기에 보유 주식이 보입니다.',
  account: '토스 계좌 목록에 종합매매 계좌가 하나가 아니어서 어느 계좌를 읽을지 모릅니다. 서버 환경변수 TOSS_ACCOUNT_SEQ에 계좌 순번을 넣으세요.',
};

/**
 * What the owner's real Toss account holds now, read from Toss (GET /api/trading/account), apart from
 * the auto-trading ledger: 국내 주식 then 해외 주식 as Toss lists them, each by market value.
 */
function RealAccountCard() {
  const state = useTradingAccount();
  const account = state !== null && 'read' in state && 'account' in state.read ? state.read.account : null;
  const total = account === null ? null : accountTotal(account);
  return (
    <Card title="토스 실제 계좌" meta={`실제 계좌 · 조회만${account === null ? '' : ` · ${seoulTime(account.at)} 기준`}`}
      summary={total?.value == null ? undefined : formatKrw(total.value)}>
      {state === null ? (
        <CardState kind="loading">토스에서 잔고를 읽는 중입니다…</CardState>
      ) : 'error' in state ? (
        <CardState kind="error">{state.error}</CardState>
      ) : 'missing' in state.read ? (
        <CardState kind="empty">{ACCOUNT_MISSING[state.read.missing]}</CardState>
      ) : (
        <RealAccountHoldings account={state.read.account} />
      )}
    </Card>
  );
}

/** A won amount, and under it the dollar amount it converts for a dollar stock (`usd` null for a won one). */
function Amount({ krw, usd, signed = false }: { krw: number | null; usd: number | null; signed?: boolean }) {
  return (
    <>
      {signed ? <Won value={krw} /> : <span className="num">{won(krw)}</span>}
      {usd !== null && (
        <small className="stocks-sub">{signed && usd !== 0 ? `${usd > 0 ? '+' : MINUS}${formatUsd(Math.abs(usd))}` : formatUsd(usd)}</small>
      )}
    </>
  );
}

/**
 * A holding; with an analysis screen its name is the link there (Tab and Enter) and a press anywhere on
 * the row opens it too, as the watchlist's rows do.
 */
function RealAccountRow({ row: { position: p, valueKrw, pnlKrw, href } }: { row: AccountRow }) {
  const dollar = p.currency === 'USD';
  return (
    // The name's link is the keyboard's way; the row's press only widens the pointer's target.
    <tr className={href === null ? undefined : 'is-link'}
      onClick={href === null ? undefined : (event) => {
        if (!(event.target as Element).closest('a')) openScreen(href);
      }}>
      <th scope="row">
        {href === null ? p.name : <AnalysisLink href={href}>{p.name}</AnalysisLink>}
        <small className="stocks-sub">{p.symbol}</small>
      </th>
      <td>{sharesText(p.quantity)}</td>
      <td>{priceText(p.avgPrice, p.currency)}</td>
      <td>{priceText(p.price, p.currency)}</td>
      <td><Amount krw={valueKrw} usd={dollar ? p.value : null} /></td>
      <td><Amount krw={pnlKrw} usd={dollar ? p.pnl : null} signed /></td>
      <td><Rate value={p.pnlRate} /></td>
    </tr>
  );
}

function RealAccountHoldings({ account }: { account: TradingAccount }) {
  const groups = accountGroups(account);
  const total = accountTotal(account);
  const dollars = groups.some((g) => g.currency === 'USD');
  return (
    <>
      <dl className="stocks-stats trading-stats">
        <div><dt>평가금액</dt><dd>{won(total.value)}</dd></div>
        <div><dt>투자 원금</dt><dd>{won(total.cost)}</dd></div>
        <div><dt>평가 손익</dt><dd><Won value={total.pnl} /> <Rate value={total.rate} /></dd></div>
        <div><dt>오늘 손익</dt><dd><Won value={total.dayPnl} /> <Rate value={total.dayRate} /></dd></div>
        {dollars && (
          <>
            <div><dt>기준 환율</dt><dd>{account.usdkrw === null ? MISSING : `${formatFixed(account.usdkrw, 2)}원/달러`}</dd></div>
            <div title="토스가 살 때의 환율까지 넣어 계산한 전체 수익률과 오늘 수익률">
              <dt>토스 수익률(환차손익 포함)</dt>
              <dd><Rate value={account.pnlRate} /> <small className="stocks-sub">오늘 <Rate value={account.dayRate} /></small></dd>
            </div>
          </>
        )}
      </dl>
      {groups.length === 0 ? (
        <p className="card-note">보유 주식이 없습니다.</p>
      ) : (
        <div className="stocks-table-wrap">
          <table className="stocks-table trading-table trading-real-table" aria-label="토스 실제 계좌 보유 주식">
            <thead>
              <tr>
                <th scope="col">종목</th>
                <th scope="col">보유 수량</th>
                <th scope="col">평균 단가</th>
                <th scope="col">현재가</th>
                <th scope="col">평가금액</th>
                <th scope="col">평가 손익</th>
                <th scope="col">수익률</th>
              </tr>
            </thead>
            {groups.map((g) => (
              <tbody key={g.market}>
                <tr>
                  <th scope="rowgroup" colSpan={7} className="trading-real-group">{g.label}<span className="stocks-sub"> {g.rows.length}종목</span></th>
                </tr>
                {g.rows.map((row) => <RealAccountRow key={row.position.symbol} row={row} />)}
                <tr className="trading-real-sum">
                  <th scope="row">{g.label} 합계</th>
                  <td colSpan={3} />
                  <td><Amount krw={g.valueKrw} usd={g.currency === 'USD' ? g.value : null} /></td>
                  <td><Amount krw={g.pnlKrw} usd={g.currency === 'USD' ? g.pnl : null} signed /></td>
                  <td><Rate value={g.rate} /></td>
                </tr>
              </tbody>
            ))}
            <tfoot>
              <tr className="trading-real-sum">
                <th scope="row">합계{dollars ? '(원화 환산)' : ''}</th>
                <td colSpan={3} />
                <td>{won(total.value)}</td>
                <td><Won value={total.pnl} /></td>
                <td><Rate value={total.rate} /></td>
              </tr>
            </tfoot>
          </table>
        </div>
      )}
      <p className="stocks-sub trading-foot">
        토스증권 계좌를 조회만 해서 토스가 준 값으로 보여 줍니다. 아래 자동투자 장부(페이퍼)와는 따로이고, 이 화면은 주문을 내지
        않습니다. 손익은 매도 수수료·세금 전입니다. 원금·손익·수익률의 원화 값은 모두 지금의 매매기준율로 환산해 환차손익이
        없고, 살 때의 환율까지 넣은 수익률은 토스가 계산한 값으로 따로 적습니다. 1분마다 다시 읽습니다.
      </p>
    </>
  );
}

function SleeveHoldings({ sleeve: s, names }: { sleeve: TradingSleeve; names: ReadonlyMap<string, string> }) {
  return (
    <section className="trading-sleeve" aria-label={`${s.id} 묶음`}>
      <header className="trading-sleeve-head">
        <h3>{s.id}<span className="stocks-sub"> {strategyLabel(s.strategy)}{s.weight === null ? ' · 설정에서 빠짐' : ` · ${percentText(s.weight)}`}</span></h3>
        <dl>
          <div><dt>자금</dt><dd>{won(s.capital)}</dd></div>
          <div><dt>현금</dt><dd>{won(s.cash)}</dd></div>
          <div><dt>평가액</dt><dd>{won(s.value)}</dd></div>
          <div><dt>평가 손익</dt><dd><Won value={s.unrealized} /></dd></div>
        </dl>
      </header>
      {s.holdings.length === 0 ? (
        <p className="card-note">보유 없음{s.cash === null ? '' : ` · 모두 현금 ${formatKrw(s.cash)}`}</p>
      ) : (
        <div className="stocks-table-wrap">
          <table className="stocks-table trading-table">
            <thead>
              <tr>
                <th scope="col">종목</th>
                <th scope="col">수량</th>
                <th scope="col">평균단가</th>
                <th scope="col">현재가</th>
                <th scope="col">평가액</th>
                <th scope="col">평가 손익</th>
                <th scope="col">수익률</th>
                <th scope="col" title="ETF 시장가와 1좌당 순자산가치(장중 iNAV)의 차이. 기록만 하고 주문 판단에는 쓰지 않습니다.">괴리율</th>
              </tr>
            </thead>
            <tbody>
              {s.holdings.map((h) => (
                <tr key={h.symbol}>
                  <th scope="row"><StockLink symbol={h.symbol} names={names} market={h.currency === 'KRW' ? 'KR' : 'US'} /></th>
                  <td>{formatFixed(h.quantity, 0)}주</td>
                  <td>{priceText(h.avgPrice, h.currency)}</td>
                  <td>{h.price === null ? MISSING : priceText(h.price, h.currency)}</td>
                  <td>{won(h.value)}</td>
                  <td><Won value={h.unrealized} /></td>
                  <td><Rate value={h.unrealized === null || h.cost <= 0 ? null : h.unrealized / h.cost} /></td>
                  <td><Premium premium={h.premium} /></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

/** An ETF holding's latest premium, flagged beyond its alert limit; its read time and basis in the tooltip. */
function Premium({ premium }: { premium: TradingHolding['premium'] }) {
  const { text, note, over } = premiumText(premium);
  const at = premium?.at === undefined ? '' : `${seoulTime(premium.at)} · `;
  return (
    <span className={`num${over ? ' trading-premium-over' : ''}`} title={note === '' ? undefined : `${at}${note}`}>
      {text}
      {over && <small className="stocks-stat-why">경고</small>}
    </span>
  );
}

// ---- 전략 ----

type Loaded<T> = { key: string; value: T } | { key: string; error: string };

/** The answer of read for key, read again whenever key changes; null while it is read. */
export function useRead<T>(key: string, read: () => Promise<T>, failed: string): Loaded<T> | null {
  const [state, setState] = useState<Loaded<T> | null>(null);
  // biome-ignore lint/correctness/useExhaustiveDependencies: key names everything read depends on
  useEffect(() => {
    let current = true;
    read().then(
      (value) => { if (current) setState({ key, value }); },
      (err: unknown) => { if (current) setState({ key, error: err instanceof Error ? err.message : failed }); },
    );
    return () => { current = false; };
  }, [key]);
  return state;
}

function StrategyView({ status }: { status: TradingStatus }) {
  // The latest quotes move the curves' last point: read again with each status.
  const loaded = useRead(status.quotesAt ?? status.tradingDay, getTradingPerformance, '성과를 읽지 못했습니다.');
  // Its history grows once a day; an hourly read picks the evening's up on a page left open.
  const levels = useRead((status.quotesAt ?? status.tradingDay).slice(0, 13), getMarketLevels, '지수 상태를 읽지 못했습니다.');
  const perf = loaded !== null && 'value' in loaded ? loaded.value : null;
  const names = useStockNames(perf?.benchmark ? [perf.benchmark.symbol] : []);
  const held = perf?.benchmark ? <><StockLink symbol={perf.benchmark.symbol} names={names} /> 보유</> : 'S&P 500 ETF 보유';
  return (
    <Grid rows={[
      [{ size: 'F', cards: { level: <MarketLevelCard read={levels} /> } }],
      [{ size: 'F', cards: {
        performance: (
          <Card title="성과 비교" meta={perf?.start ? `${perf.start} 시작 · 같은 날 같은 금액의 S&P 500 ETF 보유와 비교` : undefined}>
            {loaded === null ? (
              <CardState kind="loading">성과를 읽는 중입니다…</CardState>
            ) : 'error' in loaded ? (
              <CardState kind="error">{loaded.error}</CardState>
            ) : perf === null || perf.start === null || perf.account === null ? (
              <CardState kind="empty">
                페이퍼 엔진이 아직 시작하지 않았습니다. 처음 돈 거래일부터 계좌와 S&amp;P 500 ETF 보유의 곡선을 그립니다.
              </CardState>
            ) : (
              <Performance account={perf.account} benchmark={perf.benchmark} held={held} bar={perf.bar} />
            )}
          </Card>
        ),
      } }],
      ...(perf === null || perf.trial === null ? [] : [
        [{ size: 'F' as const, cards: { books: <BooksCard comparison={perf.comparison} plan={perf.trial} /> } }],
      ]),
      [{ size: 'F', cards: { weights: <WeightsCard status={status} perf={perf} /> } }],
      [{ size: 'F', cards: { universe: <UniverseCard /> } }],
    ]} />
  );
}

const BOOK_LABEL: Record<TradingBookRecord['book'], string> = { A: '장부 A · 현행 규칙', B: '장부 B · 시험 설정' };

/** Paper book A against book B and the held S&P 500 ETF over the days both closed, and what book B does. */
function BooksCard({ comparison, plan }: { comparison: TradingComparison | null; plan: TradingBookPlan }) {
  const held = comparison?.held ?? null;
  const names = useStockNames([...plan.sleeves.flatMap((s) => [...s.symbols, s.cash]), held?.symbol ?? ''].filter((s) => s !== ''));
  const round = `장부 B ${plan.round}회차${plan.start === null ? '' : ` ${plan.start} 시작`}`;
  const heldName = held === null ? null : <><StockLink symbol={held.symbol} names={names} /> 보유</>;
  return (
    <Card title="장부 A·B 비교" meta={comparison === null ? round
      : `${round} · ${comparison.from} ~ ${comparison.to} · 거래일 ${comparison.days}일`}>
      <div className="trading-performance">
        {comparison === null ? (
          <CardState kind="empty">두 장부가 함께 끝낸 거래일이 아직 없습니다. 첫 거래일이 끝나면 곡선을 그립니다.</CardState>
        ) : (
          <BooksResult comparison={comparison} held={heldName} />
        )}
        <div className="trading-memo">
          <p><strong>장부 B의 규칙</strong>{plan.waiting ? ' · 새 회차는 다음 국내 주문 시간에 이 규칙으로 시작합니다' : ''}</p>
          <ul>
            {bookRules(plan, (symbol) => symbolText(symbol, names)).map((rule) => <li key={rule}>{rule}</li>)}
          </ul>
        </div>
      </div>
    </Card>
  );
}

/** In place of the year's return, and the Calmar ratio made of it, over too few days (comparison.enough). */
const SHORT_SAMPLE = <span className="stocks-sub" title="거래일이 모자라 1년으로 늘린 값을 보이지 않습니다">표본 부족</span>;

function BooksResult({ comparison, held }: { comparison: TradingComparison; held: ReactNode }) {
  const verdict = comparisonVerdict(comparison);
  return (
    <>
      <BooksChart curve={comparison.curve} held={held} />
      <div className="stocks-table-wrap">
        <table className="stocks-table trading-table">
          <thead>
            <tr>
              <th scope="col">장부</th>
              <th scope="col">누적 수익</th>
              <th scope="col">연수익</th>
              <th scope="col">최대 낙폭</th>
              <th scope="col">변동성(연)</th>
              <th scope="col">샤프</th>
              <th scope="col">소르티노</th>
              <th scope="col">칼마</th>
              <th scope="col">회전율(연)</th>
              <th scope="col">체결 주문</th>
              <th scope="col">상태</th>
            </tr>
          </thead>
          <tbody>
            {[comparison.a, comparison.b].map((r) => (
              <tr key={r.book}>
                <th scope="row"><span className={`trading-key is-book-${r.book.toLowerCase()}`} aria-hidden="true" />{BOOK_LABEL[r.book]}</th>
                <td><Rate value={r.return} /></td>
                <td>{comparison.enough ? <Rate value={r.cagr} /> : SHORT_SAMPLE}</td>
                <td>{formatFixed(r.maxDrawdown * 100, 2)}%</td>
                <td>{formatFixed(r.volatility * 100, 2)}%</td>
                <td>{formatFixed(r.sharpe, 2)}</td>
                <td>{formatFixed(r.sortino, 2)}</td>
                <td>{comparison.enough ? formatFixed(r.calmar, 2) : SHORT_SAMPLE}</td>
                <td>{formatFixed(r.turnover, 2)}</td>
                <td>{r.orders}건</td>
                <td><span className={`trading-halt is-${r.halt}`}>{HALT_LABEL[r.halt]}</span></td>
              </tr>
            ))}
            {comparison.held !== null && (
              <tr>
                <th scope="row"><span className="trading-key is-benchmark" aria-hidden="true" />{held}</th>
                <td><Rate value={comparison.held.return} /></td>
                <td>{comparison.enough ? <Rate value={comparison.held.cagr} /> : SHORT_SAMPLE}</td>
                <td>{formatFixed(comparison.held.maxDrawdown * 100, 2)}%</td>
                <td>{formatFixed(comparison.held.volatility * 100, 2)}%</td>
                <td>{formatFixed(comparison.held.sharpe, 2)}</td>
                <td>{formatFixed(comparison.held.sortino, 2)}</td>
                <td>{comparison.enough ? formatFixed(comparison.held.calmar, 2) : SHORT_SAMPLE}</td>
                <td>{MISSING}</td>
                <td>{MISSING}</td>
                <td>{MISSING}</td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
      <div className="trading-memo">
        {verdict.warning !== null && <p><strong>{verdict.warning}</strong></p>}
        <p>
          <strong>판정(B 대 A): {verdict.decision}</strong> {verdict.line}
          {verdict.warning === null ? '' : '(참고)'}
        </p>
        {comparison.held !== null && (
          <>
            <p>장부 B 대 S&amp;P 500 보유: {verdictText(comparison.held.versusB, comparison.enough)}(표시만)</p>
            <p>장부 A 대 S&amp;P 500 보유: {verdictText(comparison.held.versusA, comparison.enough)}(표시만)</p>
          </>
        )}
        <p className="stocks-sub">
          두 장부는 같은 시세와 같은 확인 시각으로 돌고 가짜 주문 처리기·현금·보유·손익은 따로입니다. 장부 B의 이번 회차가 시작한 뒤 둘 다
          끝난 거래일만 비교하고, 두 장부와 S&amp;P 500 보유 모두 그 직전에서 잽니다. S&amp;P 500 보유는 분배금을 세금 뗀 뒤 다시 산
          것입니다. 기준은 {barText(comparison.verdict.drawdownLimit)}입니다: 연수익이 더 높고 샤프 비율도
          같이 높아야 하며, 최대 낙폭이 장부 A보다 그만큼 넘게 커지면 탈락입니다. 거래일 {comparison.minDays}일이 차면 'B 채택'이나 '유지'로
          판정하고 그 전에는 '판단 이르다'입니다. 채택은 표시만 하고 설정은 바꾸지 않습니다.
          {comparison.trial === '' ? '' : ` 장부 B의 보정: ${comparison.trial}.`}
        </p>
      </div>
    </>
  );
}

/** `held` names the benchmark's line: "가람 미국대형주(0DTF01) 보유". */
function Performance({ account, benchmark, held, bar }: {
  account: TradingCurve;
  benchmark: TradingBenchmark | null;
  held: ReactNode;
  bar: TradingBar;
}) {
  const acc = curveStats(account.points, account.capital);
  const bench = benchmark === null ? null : curveStats(benchmark.points, account.capital);
  const days = account.points.filter((p) => p.kind === 'close').length;
  const y = bench === null ? null : yardstick(acc, bench, bar.drawdownRise);
  return (
    <div className="trading-performance">
      {account.points.length < 2 ? (
        <CardState kind="empty">첫 거래일의 기록을 기다리는 중입니다. 장이 끝난 뒤 첫 확인이 그날을 적으면 곡선이 이어집니다.</CardState>
      ) : (
        <EquityChart account={account} benchmark={benchmark} held={held} />
      )}
      <div className="stocks-table-wrap">
        <table className="stocks-table trading-table">
          <thead>
            <tr>
              <th scope="col">비교</th>
              <th scope="col">시작 금액</th>
              <th scope="col">지금</th>
              <th scope="col">누적 수익</th>
              <th scope="col">최대 낙폭</th>
              <th scope="col">샤프</th>
            </tr>
          </thead>
          <tbody>
            <tr>
              <th scope="row"><span className="trading-key is-account" aria-hidden="true" />계좌</th>
              <td>{formatKrw(account.capital)}</td>
              <td>{formatKrw(account.points.at(-1)?.equity ?? account.capital)}</td>
              <td><Rate value={acc.returnRate} /></td>
              <td>{percentText(acc.maxDrawdown)}</td>
              <td>{acc.sharpe === null ? MISSING : formatFixed(acc.sharpe, 2)}</td>
            </tr>
            <tr>
              <th scope="row"><span className="trading-key is-benchmark" aria-hidden="true" />
                {held}</th>
              {benchmark === null || bench === null ? (
                <td colSpan={5} className="is-left">비교할 종가가 없습니다(시작 전 종가, 정기 적립 묶음의 종목).</td>
              ) : (
                <>
                  <td>{formatKrw(account.capital)}</td>
                  <td>{formatKrw(benchmark.points.at(-1)?.equity ?? account.capital)}</td>
                  <td><Rate value={bench.returnRate} /></td>
                  <td>{percentText(bench.maxDrawdown)}</td>
                  <td>{bench.sharpe === null ? MISSING : formatFixed(bench.sharpe, 2)}</td>
                </>
              )}
            </tr>
          </tbody>
        </table>
      </div>
      <div className="trading-memo">
        <p>
          <strong>판정 기준</strong> {barText(bar.drawdownRise)}(소유자 결정, 백테스트·장부 비교와 같은 기준). 수익이 더 높고 샤프 비율도
          같이 높아야 하며, 최대 낙폭이 비교 대상보다 그만큼 넘게 커지면 탈락이다.
        </p>
        {y !== null && y.meets !== null && y.sharpeGap !== null && (
          <p>
            지금: 수익 차이 {formatPointChange(y.returnGap)} · 샤프 차이 {formatSigned(y.sharpeGap, 2)} · 낙폭{' '}
            {formatPointChange(y.drawdownRise)}(허용 +{Number(y.limit.toPrecision(3))}%p)
            {y.meets ? ' → 기준 안' : ' → 기준 밖'}{days < bar.minDays ? '(참고)' : ''}
          </p>
        )}
        <p className="stocks-sub">
          {benchmark === null ? '' : `비교 대상은 ${benchmark.baseDate} 종가(${formatKrw(benchmark.baseClose)})에 자금 전체로 사서 든 것으로, 분배금은 세금을 뗀 뒤 다시 산 것으로 봅니다. 계좌의 분배금도 세금을 뗀 값입니다. `}
          {days === 0 ? '아직 끝난 거래일이 없습니다. ' : `거래일 ${days}일치 기록입니다. `}
          {days < bar.minDays
            ? `거래일 ${bar.minDays}일이 쌓이기 전에는 판정하지 않고 참고로만 봅니다.`
            : '수익·샤프 비율·최대 낙폭으로 판정합니다.'}
        </p>
      </div>
    </div>
  );
}

const CHART = { height: 200, top: 12, bottom: 24, left: 8, right: 52 } as const;

/**
 * The scales of a chart of returns (fractions) at n points spaced evenly (not to time scale) in a box
 * `width` wide: x of a point, y of a return, a line's path, and the axis's ticks (the highest, 0, the lowest).
 */
function chartScale(width: number, n: number, all: readonly number[]) {
  const lo = Math.min(0, ...all);
  const hi = Math.max(0, ...all);
  const pad = (hi - lo) * 0.1 || 0.005;
  const [min, max] = [lo - pad, hi + pad];
  const x = (i: number) => CHART.left + (width - CHART.left - CHART.right) * (n === 1 ? 0.5 : i / (n - 1));
  const y = (v: number) => CHART.top + (CHART.height - CHART.top - CHART.bottom) * (max - v) / (max - min);
  const path = (values: readonly number[]) => values.map((v, i) => `${i === 0 ? 'M' : 'L'}${x(i).toFixed(1)},${y(v).toFixed(1)}`).join('');
  const ticks = [max - pad, 0, min + pad].filter((v, i, list) => list.indexOf(v) === i);
  return { x, y, path, ticks };
}

/** A chart's figure and its width: the drawing is as wide as its box, so its type keeps the page's size. */
function useChartWidth() {
  const box = useRef<HTMLElement>(null);
  const [width, setWidth] = useState(640);
  useEffect(() => {
    const figure = box.current;
    if (figure === null) return;
    const watch = new ResizeObserver(([entry]) => { if (entry !== undefined) setWidth(Math.max(240, Math.round(entry.contentRect.width))); });
    watch.observe(figure);
    return () => watch.disconnect();
  }, []);
  return { box, width };
}

/** The axis's return ticks of a chart. */
function ChartTicks({ ticks, width, y }: { ticks: readonly number[]; width: number; y: (v: number) => number }) {
  return ticks.map((v) => (
    <g key={v}>
      <line className={v === 0 ? 'trading-zero' : 'trading-grid'} x1={CHART.left} x2={width - CHART.right} y1={y(v)} y2={y(v)} />
      <text className="trading-axis" x={width - CHART.right + 6} y={y(v) + 4}>{formatSigned(v * 100, 1)}%</text>
    </g>
  ));
}

/**
 * Both paper books' returns over the compared days on one chart, each from its own equity just before
 * the first, with the held benchmark's (`held` names it), and each book's fall from its running high
 * shaded faintly in its colour.
 */
function BooksChart({ curve, held }: { curve: TradingComparison['curve']; held: ReactNode }) {
  const { box, width } = useChartWidth();
  const { labels, a, b, held: heldValues } = booksLines(curve);
  const n = labels.length;
  const { x, y, path, ticks } = chartScale(width, n, [...a.values, ...b.values, ...(heldValues ?? [])]);
  const every = Math.max(1, Math.ceil(n / 6));
  const books = [{ id: 'b', line: b }, { id: 'a', line: a }] as const;
  return (
    <figure className="trading-chart" ref={box}>
      <figcaption className="trading-legend">
        <span className="trading-legend-item"><span className="trading-key is-book-a" aria-hidden="true" />{BOOK_LABEL.A}</span>
        <span className="trading-legend-item"><span className="trading-key is-book-b" aria-hidden="true" />{BOOK_LABEL.B}</span>
        {heldValues !== null && (
          <span className="trading-legend-item"><span className="trading-key is-benchmark" aria-hidden="true" />{held}</span>
        )}
        <span className="stocks-sub">비교 시작 직전 대비 수익률, 거래일 끝 · 옅은 면은 고점 대비 하락 구간</span>
      </figcaption>
      <svg viewBox={`0 0 ${width} ${CHART.height}`} width={width} height={CHART.height} role="img"
        aria-label={`장부 A ${formatSigned((a.values.at(-1) ?? 0) * 100, 2)}%, 장부 B ${formatSigned((b.values.at(-1) ?? 0) * 100, 2)}%${heldValues === null ? '' : `, S&P 500 보유 ${formatSigned((heldValues.at(-1) ?? 0) * 100, 2)}%`}`}>
        <ChartTicks ticks={ticks} width={width} y={y} />
        {/* The band between a book's high and its curve, drawn only where the book fell below its high. */}
        {books.map(({ id, line }) => line.values.some((v, i) => v < (line.peaks[i] ?? v)) && (
          <path key={`under-${id}`} className={`trading-under is-book-${id}`}
            d={`${path(line.peaks)}${line.values.map((v, i) => `L${x(i).toFixed(1)},${y(v).toFixed(1)}`).reverse().join('')}Z`} />
        ))}
        {labels.map((label, i) => (i % every === 0 || i === n - 1) && (
          <text key={label} className="trading-axis" x={x(i)} y={CHART.height - 6}
            textAnchor={i === 0 ? 'start' : i === n - 1 ? 'end' : 'middle'}>{label}</text>
        ))}
        {heldValues !== null && <path className="trading-line is-benchmark" d={path(heldValues)} />}
        {books.map(({ id, line }) => <path key={id} className={`trading-line is-book-${id}`} d={path(line.values)} />)}
        {books.map(({ id, line }) => line.values.map((v, i) => (
          <circle key={`${id}-${labels[i]}`} className={`trading-dot is-book-${id}`} cx={x(i)} cy={y(v)} r={2.5} />
        )))}
      </svg>
    </figure>
  );
}

/** The account's and the benchmark's return since the start, one point per curve point. */
function EquityChart({ account, benchmark, held }: { account: TradingCurve; benchmark: TradingBenchmark | null; held: ReactNode }) {
  const { box, width } = useChartWidth();
  const rate = (equity: number) => equity / account.capital - 1;
  const lines = [account.points.map((p) => rate(p.equity)), ...(benchmark === null ? [] : [benchmark.points.map((p) => rate(p.equity))])];
  const n = account.points.length;
  const { x, y: yOf, path, ticks } = chartScale(width, n, lines.flat());
  const label = (i: number) => {
    const p = account.points[i];
    if (p === undefined) return '';
    return p.kind === 'start' ? '시작' : p.kind === 'now' ? '지금' : p.date.slice(5);
  };
  // About six date labels whatever the length.
  const every = Math.max(1, Math.ceil(n / 6));
  return (
    <figure className="trading-chart" ref={box}>
      <figcaption className="trading-legend">
        <span className="trading-legend-item"><span className="trading-key is-account" aria-hidden="true" />계좌</span>
        {benchmark !== null && (
          <span className="trading-legend-item"><span className="trading-key is-benchmark" aria-hidden="true" />{held}</span>
        )}
        <span className="stocks-sub">시작 대비 수익률, 거래일 끝과 지금</span>
      </figcaption>
      <svg viewBox={`0 0 ${width} ${CHART.height}`} width={width} height={CHART.height} role="img"
        aria-label={`계좌 ${formatSigned((lines[0]?.at(-1) ?? 0) * 100, 2)}%${benchmark === null ? '' : `, 비교 ${formatSigned((lines[1]?.at(-1) ?? 0) * 100, 2)}%`}`}>
        <ChartTicks ticks={ticks} width={width} y={yOf} />
        {account.points.map((p, i) => (i % every === 0 || i === n - 1) && (
          <text key={`${p.kind}-${p.date}`} className="trading-axis" x={x(i)} y={CHART.height - 6}
            textAnchor={i === 0 ? 'start' : i === n - 1 ? 'end' : 'middle'}>{label(i)}</text>
        ))}
        {lines[1] !== undefined && <path className="trading-line is-benchmark" d={path(lines[1])} />}
        <path className="trading-line is-account" d={path(lines[0] ?? [])} />
        {(lines[0] ?? []).map((v, i) => (
          <circle key={account.points[i]?.kind + String(i)} className="trading-dot" cx={x(i)} cy={yOf(v)} r={2.5} />
        ))}
      </svg>
    </figure>
  );
}

function WeightsCard({ status, perf }: { status: TradingStatus; perf: TradingPerformance | null }) {
  const weights = sleeveWeights(status);
  const curves = new Map((perf?.sleeves ?? []).map((c) => [c.id ?? '', c]));
  return (
    <Card title="묶음별 비중과 성과" meta="목표는 설정 비중, 실제는 보유 평가액 ÷ 계좌 자산">
      {weights.length === 0 ? (
        <CardState kind="empty">아직 묶음이 없습니다.</CardState>
      ) : (
        <div className="stocks-table-wrap">
          <table className="stocks-table trading-table trading-weights">
            <thead>
              <tr>
                <th scope="col">묶음</th>
                <th scope="col" className="is-left">전략</th>
                <th scope="col">목표</th>
                <th scope="col">실제</th>
                <th scope="col" className="trading-bar-cell"><span className="sr-only">비중 막대</span></th>
                <th scope="col">누적 수익</th>
                <th scope="col">최대 낙폭</th>
              </tr>
            </thead>
            <tbody>
              {weights.map((w) => {
                const curve = curves.get(w.id);
                const stats = curve === undefined ? null : curveStats(curve.points, curve.capital);
                return (
                  <tr key={w.id}>
                    <th scope="row">{w.id}</th>
                    <td className="is-left">{strategyLabel(w.strategy)}<StrategyHelpButton strategy={w.strategy} /></td>
                    <td>{w.target === null ? MISSING : percentText(w.target)}</td>
                    <td>{w.actual === null ? MISSING : percentText(w.actual)}</td>
                    <td className="trading-bar-cell">
                      <span className="trading-bar" aria-hidden="true">
                        {w.target !== null && <span className="trading-bar-target" style={{ width: `${Math.min(100, w.target * 100)}%` }} />}
                        {w.actual !== null && <span className="trading-bar-actual" style={{ width: `${Math.min(100, w.actual * 100)}%` }} />}
                      </span>
                    </td>
                    <td><Rate value={stats?.returnRate ?? null} /></td>
                    <td>{stats === null ? MISSING : percentText(stats.maxDrawdown)}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      <p className="stocks-sub trading-foot">
        정기 적립은 자금을 12달에 나눠 넣으므로 처음 몇 달은 실제 비중이 목표보다 낮은 것이 규칙대로입니다. 남는 몫은 묶음에 현금으로
        있습니다. 묶음의 누적 수익은 묶음 자금 대비입니다.
      </p>
    </Card>
  );
}

/**
 * The ? beside a strategy's name: hovering it with a mouse shows what the strategy does (STRATEGY_HELP),
 * a press (a tap, Enter or Space) pins it until pressed again, a press outside, Escape or a scroll. The
 * panel is a popover in the top layer, so the scrolling table does not clip it.
 */
function StrategyHelpButton({ strategy }: { strategy: string }) {
  const [shown, setShown] = useState<'closed' | 'hover' | 'pinned'>('closed');
  const button = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLDivElement>(null);
  const id = useId();
  const open = shown !== 'closed';
  useEffect(() => {
    const b = button.current;
    const p = panel.current;
    if (!open || b === null || p === null) return;
    p.showPopover();
    const r = b.getBoundingClientRect();
    const gap = 6;
    p.style.left = `${Math.max(gap, Math.min(r.left, window.innerWidth - p.offsetWidth - gap))}px`;
    p.style.top = r.bottom + gap + p.offsetHeight <= window.innerHeight
      ? `${r.bottom + gap}px` : `${Math.max(gap, r.top - gap - p.offsetHeight)}px`;
    const close = () => setShown('closed');
    const onKey = (event: KeyboardEvent) => { if (event.key === 'Escape') close(); };
    const onPress = (event: PointerEvent) => {
      if (event.target instanceof Node && !b.contains(event.target) && !p.contains(event.target)) close();
    };
    window.addEventListener('scroll', close, true);
    window.addEventListener('resize', close);
    document.addEventListener('keydown', onKey);
    document.addEventListener('pointerdown', onPress);
    return () => {
      window.removeEventListener('scroll', close, true);
      window.removeEventListener('resize', close);
      document.removeEventListener('keydown', onKey);
      document.removeEventListener('pointerdown', onPress);
      p.hidePopover();
    };
  }, [open]);
  const help = STRATEGY_HELP[strategy];
  if (help === undefined) return null;
  const label = strategyLabel(strategy);
  return (
    <>
      <button ref={button} type="button" className="strategy-help-button" aria-expanded={open} aria-controls={id}
        aria-label={`${label} 설명`}
        onPointerEnter={(event) => { if (event.pointerType === 'mouse') setShown((now) => (now === 'closed' ? 'hover' : now)); }}
        onPointerLeave={(event) => { if (event.pointerType === 'mouse') setShown((now) => (now === 'hover' ? 'closed' : now)); }}
        onClick={() => setShown((now) => (now === 'pinned' ? 'closed' : 'pinned'))}>
        ?
      </button>
      <div ref={panel} id={id} popover="manual" className="strategy-help">
        <strong>{label}</strong>
        <dl>
          <dt>사는 것</dt>
          <dd>{help.buys}</dd>
          <dt>판단 기준</dt>
          <dd>{help.basis}</dd>
          <dt>사고팔 때</dt>
          <dd>{help.timing}</dd>
          <dt>막는 장치</dt>
          <dd>{help.guards} {COMMON_GUARDS}</dd>
          <dt>비중</dt>
          <dd>{help.weight}</dd>
        </dl>
      </div>
    </>
  );
}

// ---- 주문 내역·로그 ----

const SPANS = [7, 30, 90] as const;
const OUTCOMES: readonly Outcome[] = ['filled', 'hand', 'open', 'canceled', 'risk', 'book', 'broker', 'unknown'];

function OrdersView({ status }: { status: TradingStatus }) {
  const [days, setDays] = useEntryState<(typeof SPANS)[number]>('days', 7);
  const [filter, setFilter] = useEntryState<LogFilter>('filter', { sleeve: '', symbol: '', outcome: '' });
  // The orders the owner folded or unfolded, by id; the others show the newest eight unfolded.
  const [folds, setFolds] = useEntryState<Readonly<Record<number, boolean>>>('folds', {});
  const { from, to } = logSpan(status.tradingDay, days);
  // A new intent shows with the next status (the newest one changes).
  const loaded = useRead(`${from}/${to}/${status.recentIntents[0]?.updatedAt ?? ''}`, () => getTradingLog(from, to),
    '주문 기록을 읽지 못했습니다.');
  const log: TradingLog | null = loaded !== null && 'value' in loaded ? loaded.value : null;
  const sleeves = [...new Set([...status.sleeves.map((s) => s.id), ...(log?.intents ?? []).map((i) => i.sleeve)])];
  const symbols = [...new Set((log?.intents ?? []).map((i) => i.symbol))].sort();
  const names = useStockNames([...symbols, ...(log?.dividends ?? []).map((d) => d.symbol)]);
  const shown = log === null ? [] : filterIntents(log.intents, filter);
  const toolbar = (
    <div className="trading-filters">
      {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons */}
      <div className="stocks-segment" role="group" aria-label="기간">
        {SPANS.map((d) => <button key={d} type="button" aria-pressed={days === d} onClick={() => setDays(d)}>{d}일</button>)}
      </div>
      <label>
        <span className="sr-only">묶음</span>
        <select value={filter.sleeve} onChange={(e) => setFilter({ ...filter, sleeve: e.target.value })}>
          <option value="">묶음 전체</option>
          {sleeves.map((s) => <option key={s} value={s}>{s}</option>)}
        </select>
      </label>
      <label>
        <span className="sr-only">종목</span>
        <select value={filter.symbol} onChange={(e) => setFilter({ ...filter, symbol: e.target.value })}>
          <option value="">종목 전체</option>
          {symbols.map((s) => <option key={s} value={s}>{symbolText(s, names)}</option>)}
        </select>
      </label>
      <label>
        <span className="sr-only">결과</span>
        <select value={filter.outcome} onChange={(e) => setFilter({ ...filter, outcome: e.target.value as Outcome | '' })}>
          <option value="">결과 전체</option>
          {OUTCOMES.map((o) => <option key={o} value={o}>{OUTCOME_LABEL[o]}</option>)}
        </select>
      </label>
    </div>
  );
  return (
    <Grid rows={[[
      { size: 'L', cards: {
        timeline: (
          <Card title="주문 타임라인" meta={`${from} ~ ${to} · 최신순`} toolbar={toolbar}>
            {loaded === null ? (
              <CardState kind="loading">주문 기록을 읽는 중입니다…</CardState>
            ) : 'error' in loaded ? (
              <CardState kind="error">{loaded.error}</CardState>
            ) : shown.length === 0 ? (
              <CardState kind="empty">
                {log !== null && log.intents.length > 0
                  ? `조건에 맞는 주문이 없습니다(이 기간 전체 ${log.intents.length}건).`
                  : '이 기간에 주문 의도가 없습니다. 전략이 판단해 위험 검사까지 간 주문만 남습니다(쿨다운·시세·호가 대기는 남지 않습니다).'}
              </CardState>
            ) : (
              <ol className="trading-timeline">
                {shown.map((intent, index) => (
                  <IntentItem key={intent.id} intent={intent} names={names} open={folds[intent.id] ?? index < 8}
                    onFold={(open) => setFolds({ ...folds, [intent.id]: open })} />
                ))}
              </ol>
            )}
          </Card>
        ),
      } },
      { size: 'S', cards: {
        audit: (
          <Card title="정지·재개 기록" meta={`${from} ~ ${to}`}>
            {loaded === null ? (
              <CardState kind="loading">기록을 읽는 중입니다…</CardState>
            ) : log === null ? (
              <CardState kind="error">{'error' in loaded ? loaded.error : ''}</CardState>
            ) : log.audit.length === 0 ? (
              <CardState kind="empty">이 기간에 정지·재개·한도 변경이 없습니다.</CardState>
            ) : (
              <ol className="trading-audit">{log.audit.map((e) => <AuditItem key={e.id} entry={e} />)}</ol>
            )}
          </Card>
        ),
        dividends: log !== null && (
          <Card title="분배금 입금" meta={`${from} ~ ${to}`}>
            {log.dividends.length === 0 ? (
              <CardState kind="empty">이 기간에 넣은 분배금이 없습니다.</CardState>
            ) : (
              <ol className="trading-audit">{log.dividends.map((d) => <DividendItem key={d.id} dividend={d} names={names} />)}</ol>
            )}
          </Card>
        ),
      } },
    ]]} />
  );
}

function IntentItem({ intent, names, open, onFold }: {
  intent: TradingIntent;
  names: ReadonlyMap<string, string>;
  open: boolean;
  onFold(open: boolean): void;
}) {
  const outcome = intentOutcome(intent);
  const side = intent.side === 'buy' ? '매수' : '매도';
  return (
    <li className="trading-intent">
      <details open={open} onToggle={(event) => { if (event.currentTarget.open !== open) onFold(event.currentTarget.open); }}>
        <summary className="trading-intent-head">
          <time dateTime={intent.createdAt}>{seoulTime(intent.createdAt)}</time>
          <span className="trading-intent-what">
            <strong><StockLink symbol={intent.symbol} names={names} market={intent.market} /></strong> {side} {formatFixed(intent.quantity, 0)}주
            {intent.limitPrice !== null && ` · 지정가 ${priceText(intent.limitPrice, intent.currency)}`}
          </span>
          <span className="stocks-sub">{intent.sleeve}</span>
          <span className={`trading-outcome is-${outcome}`}>{OUTCOME_LABEL[outcome]}
            {outcome === 'filled' || outcome === 'hand' || intent.filledQuantity === 0 ? '' : ` · ${formatFixed(intent.filledQuantity, 0)}주 체결`}</span>
        </summary>
        <ol className="trading-steps">
          {timeline(intent).map((step) => (
            <li key={`${step.kind}-${step.title}-${step.at ?? ''}`} className={`trading-step is-${step.tone}`}>
              <div className="trading-step-head">
                <span>{step.title}</span>
                {step.at !== null && <time className="stocks-sub" dateTime={step.at}>{seoulTime(step.at)}</time>}
              </div>
              {step.lines.length > 0 && <p>{step.lines.join(' · ')}</p>}
            </li>
          ))}
        </ol>
      </details>
    </li>
  );
}

function DividendItem({ dividend: d, names }: { dividend: TradingDividend; names: ReadonlyMap<string, string> }) {
  return (
    <li className="trading-audit-item">
      <div className="trading-step-head">
        <strong><StockLink symbol={d.symbol} names={names} market={d.currency === 'KRW' ? 'KR' : 'US'} /> 분배금 {formatKrw(d.net)}</strong>
        <time className="stocks-sub" dateTime={d.at}>{seoulTime(d.at)}</time>
      </div>
      <p>
        {d.sleeve} · 배당락 {d.exDate} 전 {formatFixed(d.shares, 0)}주 × {priceText(d.amount, d.currency)} · 원천징수{' '}
        {formatFixed(d.rate * 100, 1)}% {formatKrw(d.tax)} · 지급 추정일 {d.payDate}
      </p>
    </li>
  );
}

function AuditItem({ entry }: { entry: TradingAuditEntry }) {
  const { title, change, reason } = auditText(entry);
  const why = reason === '' ? '' : reasonLabel({ changedBy: entry.actor, reason });
  return (
    <li className={`trading-audit-item is-${entry.action}`}>
      <div className="trading-step-head">
        <strong>{title}</strong>
        <time className="stocks-sub" dateTime={entry.at}>{seoulTime(entry.at)}</time>
      </div>
      <p>{[change, ACTOR_LABEL[entry.actor], why].filter((s) => s !== '').join(' · ')}</p>
    </li>
  );
}
