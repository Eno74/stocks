import { useEffect, useRef, useState } from 'react';
import { Grid } from '../layout/Grid.tsx';
import { formatFixed, formatKrw, formatLargeAmount, formatSigned, MISSING, toneAt } from '../lib/format.ts';
import { useTradingStatus } from '../lib/trading.ts';
import { Card, CardState } from '../ui/Card.tsx';
import {
  type AccountResult,
  type AnnuityAge,
  ASSET_CLASSES,
  type AssetClass,
  type Comparison,
  compareAccounts,
  compareByYear,
  INCOMES,
  incomeProfile,
  type IsaResult,
  type PaperPart,
  paperMix,
  type PensionResult,
  RULES,
  type TaxInputs,
  withLocal,
} from './accountTax.ts';

const CLASS_LABEL: Record<AssetClass, string> = {
  domestic: '국내주식형',
  foreign: '해외주식형(국내 상장)',
  bond: '채권형·기타',
};

const AGE_LABEL: Record<AnnuityAge, string> = { under70: '70세 미만', from70: '70대', from80: '80세 이상' };

const CYCLES = [
  { value: 0, label: '한 계좌 유지' },
  { value: 3, label: '3년마다 새로' },
  { value: 5, label: '5년마다 새로' },
] as const;

/** The form as typed: numbers stay text until they are read. */
interface Form {
  monthly: string;
  years: string;
  annualReturn: string;
  distributionShare: string;
  weights: Record<AssetClass, string>;
  income: string;
  annuityAge: AnnuityAge;
  isaCycle: number;
  isaToPension: boolean;
}

// Made-up starting values; the weights are the first sleeve mix's targets (docs/trading.md 9).
const START: Form = {
  monthly: '30',
  years: '10',
  annualReturn: '7',
  distributionShare: '20',
  weights: { domestic: '20', foreign: '55', bond: '25' },
  income: 'none',
  annuityAge: 'under70',
  isaCycle: 0,
  isaToPension: false,
};

/** A rate as a percentage, one decimal when it has one: 15.4%, 10%. */
const pct = (rate: number) => `${formatFixed(rate * 100, 1).replace(/\.0$/, '')}%`;

/** The inputs of a form, or what is wrong with it. */
function readForm(f: Form): { inputs: TaxInputs } | { error: string } {
  const num = (text: string) => (text.trim() === '' ? Number.NaN : Number(text));
  const monthly = num(f.monthly);
  const years = num(f.years);
  const annualReturn = num(f.annualReturn);
  const share = num(f.distributionShare);
  if (!(monthly > 0 && monthly <= 10_000)) return { error: '월 납입액은 0보다 크고 1억 원 이하(만 원 단위)로 넣으세요.' };
  if (!(Number.isInteger(years) && years >= 1 && years <= 50)) return { error: '기간은 1~50년의 정수로 넣으세요.' };
  if (!(annualReturn >= -50 && annualReturn <= 50)) return { error: '기대 연수익은 −50~50%로 넣으세요.' };
  if (!(share >= 0 && share <= 100)) return { error: '분배금 비율은 0~100%로 넣으세요.' };
  const weights = { domestic: num(f.weights.domestic), foreign: num(f.weights.foreign), bond: num(f.weights.bond) };
  if (ASSET_CLASSES.some((c) => !(weights[c] >= 0)) || weights.domestic + weights.foreign + weights.bond <= 0) {
    return { error: '비중은 0 이상으로 넣고 합이 0보다 커야 합니다.' };
  }
  return {
    inputs: {
      monthly: monthly * 10_000,
      years,
      annualReturn: annualReturn / 100,
      distributionShare: share / 100,
      weights,
      wage: INCOMES.find((i) => i.id === f.income)?.wage ?? 0,
      annuityAge: f.annuityAge,
      isaCycle: f.isaCycle,
      isaToPension: f.isaToPension,
    },
  };
}

/**
 * 계좌 세금 비교: the same monthly saving in a general account, an ISA and a pension savings account,
 * after the 2026 taxes (docs/account-tax.md). Computed in the browser; nothing here is saved or sent.
 */
export function AccountTaxScreen() {
  const [form, setForm] = useState<Form>(START);
  const read = readForm(form);
  const inputs = 'inputs' in read ? read.inputs : null;
  // At most 50 years: every year's comparison is a few thousand steps, cheap enough for each keystroke.
  const comparison = inputs === null ? null : compareAccounts(inputs);
  const byYear = inputs === null ? [] : compareByYear(inputs);
  return (
    <Grid rows={[
      [
        { size: 'M', cards: { inputs: <InputsCard form={form} onChange={setForm} /> } },
        { size: 'M', cards: {
          result: (
            <Card title="세후 결과" meta="참고용 · 세법은 바뀔 수 있음">
              {'error' in read ? <CardState kind="error">{read.error}</CardState>
                : comparison === null || inputs === null ? <CardState kind="empty">비중을 넣으세요.</CardState>
                : <ResultView c={comparison} inputs={inputs} />}
            </Card>
          ),
        } },
      ],
      [{ size: 'F', cards: {
        years: <YearsCard rows={byYear} />,
      } }],
      [{ size: 'F', cards: { rules: <RulesCard /> } }],
    ]} />
  );
}

// ---- 입력 ----

function InputsCard({ form, onChange }: { form: Form; onChange: (f: Form) => void }) {
  const set = <K extends keyof Form>(key: K, value: Form[K]) => onChange({ ...form, [key]: value });
  const { status, error } = useTradingStatus();
  const [loaded, setLoaded] = useState<{ parts: PaperPart[] } | { error: string } | null>(null);
  const profile = incomeProfile(INCOMES.find((i) => i.id === form.income)?.wage ?? 0);
  const share = Number(form.distributionShare) / 100 * Number(form.annualReturn);
  const weightSum = ASSET_CLASSES.reduce((s, c) => s + (Number(form.weights[c]) || 0), 0);

  function loadPaper() {
    if (status === null) return;
    const mix = paperMix(status);
    if (mix.weights === null) {
      setLoaded({ error: '페이퍼 계좌에 원화 보유 종목이 없습니다.' });
      return;
    }
    const w = mix.weights;
    onChange({ ...form, weights: { domestic: String(w.domestic), foreign: String(w.foreign), bond: String(w.bond) } });
    setLoaded({ parts: mix.parts });
  }

  return (
    <Card title="입력" meta="예시 값으로 시작합니다">
      <form className="tax-form" onSubmit={(event) => event.preventDefault()}>
        <label>
          <span>월 납입액(만 원)</span>
          <input className="tax-input" type="number" inputMode="decimal" min={1} step={1} value={form.monthly}
            onChange={(e) => set('monthly', e.target.value)} />
        </label>
        <label>
          <span>기간(년)</span>
          <input className="tax-input" type="number" inputMode="numeric" min={1} max={50} step={1} value={form.years}
            onChange={(e) => set('years', e.target.value)} />
        </label>
        <label>
          <span>기대 연수익(%)</span>
          <input className="tax-input" type="number" inputMode="decimal" step={0.5} value={form.annualReturn}
            onChange={(e) => set('annualReturn', e.target.value)} />
        </label>
        <label>
          <span>분배금 비율(연수익 중 %)</span>
          <input className="tax-input" type="number" inputMode="decimal" min={0} max={100} step={5} value={form.distributionShare}
            onChange={(e) => set('distributionShare', e.target.value)} />
          <small className="tax-hint">{Number.isFinite(share) ? `연 분배율 ${formatFixed(Math.max(share, 0), 2)}%` : MISSING}</small>
        </label>

        <fieldset className="tax-weights is-wide">
          <legend>비중(%)</legend>
          {ASSET_CLASSES.map((c) => (
            <label key={c}>
              <span>{CLASS_LABEL[c]}</span>
              <input className="tax-input" type="number" inputMode="decimal" min={0} max={100} step={5} value={form.weights[c]}
                onChange={(e) => onChange({ ...form, weights: { ...form.weights, [c]: e.target.value } })} />
            </label>
          ))}
          <div className="tax-weights-tools">
            <button type="button" className="pill" disabled={status === null} onClick={loadPaper}
              title={status === null ? (error ?? '자동투자 상태를 읽는 중입니다') : undefined}>
              페이퍼 조합 불러오기
            </button>
            <small className="tax-hint">
              합 {formatFixed(weightSum, 1)}%{Math.abs(weightSum - 100) > 0.05 && weightSum > 0 ? ' · 비율대로 100%로 맞춰 계산' : ''}
            </small>
          </div>
          {loaded !== null && <PaperNote loaded={loaded} />}
        </fieldset>

        <label className="is-wide">
          <span>소득</span>
          <select className="tax-input" value={form.income} onChange={(e) => set('income', e.target.value)}>
            {INCOMES.map((i) => <option key={i.id} value={i.id}>{i.label}</option>)}
          </select>
          <small className="tax-hint">
            {profile.wage === 0
              ? '낼 소득세가 없어 연금저축 세액공제 효과는 0원입니다. ISA는 만 19세 이상이면 일반형으로 가입합니다.'
              : `추정 결정세액 ${formatLargeAmount(profile.decidedTax, 'KRW')} · 연금저축 공제율 ${pct(withLocal(profile.creditRate))} · 공제 연 최대 ${
                formatLargeAmount(Math.min(RULES.pension.creditBase * profile.creditRate, profile.decidedTax) * (1 + RULES.local), 'KRW')} · ${
                profile.commoner ? '서민형 ISA 가능' : 'ISA는 일반형'}`}
          </small>
        </label>

        <div className="tax-choice is-wide">
          <span id="tax-cycle" className="tax-choice-label">ISA</span>
          {/* biome-ignore lint/a11y/useSemanticElements: a fieldset would nest inside the form's own grid as a second form group */}
          <div className="stocks-segment" role="group" aria-labelledby="tax-cycle">
            {CYCLES.map((c) => (
              <button key={c.value} type="button" aria-pressed={form.isaCycle === c.value} onClick={() => set('isaCycle', c.value)}>{c.label}</button>
            ))}
          </div>
          <label className="tax-check">
            <input type="checkbox" checked={form.isaToPension} onChange={(e) => set('isaToPension', e.target.checked)} />
            만기 자금을 연금저축으로 옮기기(추가 세액공제)
          </label>
        </div>
        <div className="tax-choice is-wide">
          <span id="tax-age" className="tax-choice-label">연금 받을 때 나이</span>
          {/* biome-ignore lint/a11y/useSemanticElements: see above */}
          <div className="stocks-segment" role="group" aria-labelledby="tax-age">
            {(Object.keys(AGE_LABEL) as AnnuityAge[]).map((age) => (
              <button key={age} type="button" aria-pressed={form.annuityAge === age} onClick={() => set('annuityAge', age)}>
                {AGE_LABEL[age]} {pct(withLocal(RULES.pension.annuity[age]))}
              </button>
            ))}
          </div>
        </div>
      </form>
    </Card>
  );
}

function PaperNote({ loaded }: { loaded: { parts: PaperPart[] } | { error: string } }) {
  if ('error' in loaded) return <p className="tax-hint is-wide">{loaded.error}</p>;
  const named = (p: PaperPart) => p.cls === null ? `${p.symbol} 제외(달러 종목)` : `${p.symbol} ${p.single ? '개별 주식→국내주식형' : CLASS_LABEL[p.cls]}`;
  return (
    <p className="tax-hint is-wide">
      페이퍼 계좌의 보유 평가액(현금 제외)으로 불러왔습니다: {loaded.parts.map(named).join(' · ')}.
      {loaded.parts.some((p) => p.single) ? ' 개별 주식은 연금저축에 담을 수 없습니다.' : ''}
    </p>
  );
}

// ---- 결과 ----

/** A difference in won in its direction's colour: +1,234,000원. */
function Gap({ value }: { value: number }) {
  return <span className={`num stock-${toneAt(value, 0)}`}>{`${formatSigned(value, 0)}원`}</span>;
}

interface Row {
  key: string;
  name: string;
  result: AccountResult | null;
  /** Why there is no result, or a word on the one there is. */
  note: string;
}

function rowsOf(c: Comparison, inputs: TaxInputs): Row[] {
  const isaNote = (r: IsaResult) => [
    r.early ? '3년 안에 해지해 감면세액 추징(15.4%)' : '',
    r.accounts > 1 ? `계좌 ${r.accounts}개` : '',
    r.transfer === null ? '' : '만기 자금 연금 이전 포함',
  ].filter(Boolean).join(' · ');
  const pensionNote = (r: PensionResult | null) => r?.separate ? '연 1,500만 원 넘게 받아 16.5% 분리과세' : '';
  return [
    { key: 'general', name: '일반 계좌', result: c.general, note: '' },
    { key: 'isa', name: 'ISA 일반형', result: c.isa, note: isaNote(c.isa) },
    { key: 'isaCommoner', name: 'ISA 서민형', result: c.isaCommoner,
      note: c.isaCommoner === null ? '가입 대상 아님(총급여 5,000만 원 이하 근로자)' : isaNote(c.isaCommoner) },
    { key: 'pensionAnnuity', name: '연금저축 · 연금으로 받기', result: c.pensionAnnuity,
      note: c.pensionAnnuity === null ? '가입 5년이 지나야 연금으로 받을 수 있음' : pensionNote(c.pensionAnnuity) ||
        `만 55세 이후 ${RULES.pension.payoutYears}년에 나눠 받는다고 봄 · ${pct(withLocal(RULES.pension.annuity[inputs.annuityAge]))}` },
    { key: 'pensionCancel', name: '연금저축 · 기간 끝에 해지', result: c.pensionCancel, note: '기타소득세 16.5%' },
  ];
}

function ResultView({ c, inputs }: { c: Comparison; inputs: TaxInputs }) {
  const rows = rowsOf(c, inputs);
  const best = rows.reduce<Row | null>((top, r) => (r.result !== null && (top?.result == null || r.result.final > top.result.final) ? r : top), null);
  const overflow = Math.max(c.isa.overflow, c.pensionCancel.overflow);
  const comprehensive = Math.max(c.general.comprehensiveYears, c.isa.comprehensiveYears, c.pensionCancel.comprehensiveYears);
  return (
    <div className="tax-result">
      <p className="tax-caution">참고용 계산입니다. 세법은 바뀔 수 있고, 수수료·보수·환율과 외국에서 뗀 세금은 넣지 않았습니다.</p>
      <p className="tax-lead">
        {inputs.years}년 동안 {formatKrw(c.general.contributed)}을 넣을 때
        {best?.result == null ? '' : ` 가장 많이 남는 것은 ${best.name}(${formatKrw(best.result.final)})입니다.`}
      </p>
      <div className="stocks-table-wrap">
        <table className="stocks-table tax-table">
          <thead>
            <tr>
              <th scope="col">계좌</th>
              <th scope="col">세후 최종액</th>
              <th scope="col">낸 세금</th>
              <th scope="col">세액공제</th>
              <th scope="col">일반 계좌 대비</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr key={r.key} className={r.key === best?.key ? 'is-best' : undefined}>
                <th scope="row">
                  {r.name}
                  {r.note !== '' && <small className="tax-row-note">{r.note}</small>}
                </th>
                {r.result === null ? (
                  <td colSpan={4} className="is-left tax-na">해당 없음</td>
                ) : (
                  <>
                    <td>{formatKrw(r.result.final)}</td>
                    <td>{formatKrw(r.result.tax)}</td>
                    <td>{r.result.credit > 0 ? formatKrw(r.result.credit) : MISSING}</td>
                    <td>{r.key === 'general' ? MISSING : <Gap value={r.result.final - c.general.final} />}</td>
                  </>
                )}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <ul className="tax-notes">
        {overflow > 0 && <li>ISA·연금저축 납입 한도를 넘는 {formatKrw(overflow)}은 그 계좌 결과 안에서 일반 계좌에 넣은 것으로 계산했습니다.</li>}
        {comprehensive > 0 && (
          <li>일반 계좌의 금융소득(분배금과 과세되는 매매차익)이 연 2,000만 원을 넘은 해가 있어 종합과세 추가 세금을 넣었습니다(최대 {comprehensive}해). 그해는 건강보험 피부양자 소득 요건(연 2,000만 원)도 넘습니다.</li>
        )}
        {c.isa.transfer !== null && (
          <li>
            ISA 만기 {formatKrw(c.isa.transfer.amount)}을 연금저축으로 옮기면 세액공제 {formatKrw(c.isa.transfer.credit)}을 받고, 공제받은 몫은
            연금으로 받을 때 {formatKrw(c.isa.transfer.laterTax)}을 냅니다(둘 다 ISA 줄에 넣음). 옮긴 돈은 만 55세 이후에 연금으로 받습니다.
          </li>
        )}
        <li>세후 최종액은 기간 끝에 모두 팔았을 때 남는 돈에, 연금저축은 해마다 받은 세액공제(다시 투자하지 않음)를 더한 값입니다.</li>
      </ul>
    </div>
  );
}

// ---- 연도별 ----

const LINES = [
  { key: 'general', label: '일반 계좌', pick: (c: Comparison) => c.general.final },
  { key: 'isa', label: 'ISA 일반형', pick: (c: Comparison) => c.isa.final },
  { key: 'isaCommoner', label: 'ISA 서민형', pick: (c: Comparison) => c.isaCommoner?.final ?? null },
  { key: 'pensionAnnuity', label: '연금저축(연금)', pick: (c: Comparison) => c.pensionAnnuity?.final ?? null },
  { key: 'pensionCancel', label: '연금저축(해지)', pick: (c: Comparison) => c.pensionCancel.final },
] as const;

type ChartMode = 'gap' | 'value';
const MODES: readonly { id: ChartMode; label: string }[] = [
  { id: 'gap', label: '일반 계좌 대비' },
  { id: 'value', label: '세후 금액' },
];

/** One line of the chart: a value per year, null where the account does not apply. */
interface Series {
  key: string;
  label: string;
  values: (number | null)[];
}

const CHART = { height: 220, top: 12, bottom: 24, left: 8, right: 64 } as const;

/** 만 원 without decimals for the table: 12,345. */
const man = (won: number) => formatFixed(won / 10_000, 0);

function YearsCard({ rows }: { rows: Comparison[] }) {
  const [mode, setMode] = useState<ChartMode>('gap');
  const shown = LINES.filter((l) => rows.some((c) => l.pick(c) !== null));
  const series: Series[] = mode === 'value'
    ? [{ key: 'paid', label: '납입 합계', values: rows.map((c) => c.general.contributed) },
      ...shown.map((l) => ({ key: l.key, label: l.label, values: rows.map((c) => l.pick(c)) }))]
    : shown.filter((l) => l.key !== 'general').map((l) => ({
      key: l.key, label: l.label, values: rows.map((c) => {
        const v = l.pick(c);
        return v === null ? null : v - c.general.final;
      }),
    }));
  return (
    <Card title="연도별" meta="그해 끝에 모두 찾으면 남는 돈(세후)" toolbar={
      // biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a toolbar of toggle buttons
      <div className="stocks-segment" role="group" aria-label="그래프">
        {MODES.map((m) => <button key={m.id} type="button" aria-pressed={mode === m.id} onClick={() => setMode(m.id)}>{m.label}</button>)}
      </div>
    }>
      {rows.length === 0 ? <CardState kind="empty">입력을 고치면 연도별 결과가 보입니다.</CardState> : (
        <div className="tax-years">
          <YearsChart years={rows.length} series={series} gap={mode === 'gap'} />
          <div className="stocks-table-wrap tax-years-table">
            <table className="stocks-table tax-table">
              <caption className="sr-only">연차별 세후 금액(만 원)</caption>
              <thead>
                <tr>
                  <th scope="col">연차</th>
                  <th scope="col">납입 합계</th>
                  {shown.map((l) => <th key={l.key} scope="col">{l.label}</th>)}
                </tr>
              </thead>
              <tbody>
                {rows.map((c, i) => (
                  // biome-ignore lint/suspicious/noArrayIndexKey: one row per year, in order
                  <tr key={i}>
                    <th scope="row">{i + 1}년</th>
                    <td>{man(c.general.contributed)}</td>
                    {shown.map((l) => {
                      const v = l.pick(c);
                      return <td key={l.key}>{v === null ? MISSING : man(v)}</td>;
                    })}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <p className="tax-years-note">
            표는 만 원 단위. 해마다 그해 끝에 끝냈다고 보고 계산했습니다: ISA는 3년 전이면 감면세액 추징, 연금저축(연금)은 가입 5년부터.
          </p>
        </div>
      )}
    </Card>
  );
}

/** The series by year; in the gap mode the zero line is the general account. */
function YearsChart({ years, series, gap }: { years: number; series: Series[]; gap: boolean }) {
  const box = useRef<HTMLElement>(null);
  const [width, setWidth] = useState(640);
  useEffect(() => {
    const figure = box.current;
    if (figure === null) return;
    const watch = new ResizeObserver(([entry]) => { if (entry !== undefined) setWidth(Math.max(240, Math.round(entry.contentRect.width))); });
    watch.observe(figure);
    return () => watch.disconnect();
  }, []);
  const values = series.flatMap((s) => s.values.filter((v): v is number => v !== null));
  const lo = Math.min(0, ...values);
  const hi = Math.max(0, ...values);
  const pad = (hi - lo) * 0.08 || 10_000;
  const [min, max] = [lo - (lo < 0 ? pad : 0), hi + pad];
  const x = (i: number) => CHART.left + (width - CHART.left - CHART.right) * (years === 1 ? 0.5 : i / (years - 1));
  const y = (v: number) => CHART.top + (CHART.height - CHART.top - CHART.bottom) * (max - v) / (max - min);
  const path = (vs: (number | null)[]) => {
    let d = '';
    let pen = 'M';
    vs.forEach((v, i) => {
      if (v === null) {
        pen = 'M';
        return;
      }
      d += `${pen}${x(i).toFixed(1)},${y(v).toFixed(1)}`;
      pen = 'L';
    });
    return d;
  };
  const amount = (v: number) => formatLargeAmount(v, 'KRW', gap);
  const every = Math.max(1, Math.ceil(years / 8));
  // The zero line, then the extremes unless their labels would touch one already kept.
  const ticks: number[] = [];
  for (const v of [0, hi, lo]) if (ticks.every((k) => Math.abs(y(k) - y(v)) >= 14)) ticks.push(v);
  const lastOf = (s: Series) => s.values.at(-1) ?? null;
  return (
    <figure className="tax-chart" ref={box}>
      <figcaption className="trading-legend">
        {gap && <span className="trading-legend-item"><span className="tax-key is-zero" aria-hidden="true" />일반 계좌(0)</span>}
        {series.map((s) => (
          <span key={s.key} className="trading-legend-item"><span className={`tax-key is-${s.key}`} aria-hidden="true" />{s.label}</span>
        ))}
      </figcaption>
      <svg viewBox={`0 0 ${width} ${CHART.height}`} width={width} height={CHART.height} role="img"
        aria-label={`${years}년 뒤${gap ? ' 일반 계좌 대비' : ''} ${series.map((s) => {
          const v = lastOf(s);
          return `${s.label} ${v === null ? MISSING : amount(v)}`;
        }).join(', ')}`}>
        {ticks.map((v) => (
          <g key={v}>
            <line className={v === 0 ? 'trading-zero' : 'trading-grid'} x1={CHART.left} x2={width - CHART.right} y1={y(v)} y2={y(v)} />
            <text className="trading-axis" x={width - CHART.right + 6} y={y(v) + 4}>{amount(v)}</text>
          </g>
        ))}
        {Array.from({ length: years }, (_, i) => (i % every === 0 || i === years - 1) && (
          // biome-ignore lint/suspicious/noArrayIndexKey: one label per year
          <text key={i} className="trading-axis" x={x(i)} y={CHART.height - 6}
            textAnchor={years === 1 ? 'middle' : i === 0 ? 'start' : i === years - 1 ? 'end' : 'middle'}>
            {i + 1}년
          </text>
        ))}
        {series.map((s) => <path key={s.key} className={`tax-line is-${s.key}`} d={path(s.values)} />)}
      </svg>
    </figure>
  );
}

// ---- 적용한 규칙 ----

function RulesCard() {
  const r = RULES;
  const p = r.pension;
  // The rules' amounts are round: 2,000만, 1억.
  const won = (v: number) => (v >= 1e8 ? `${formatFixed(v / 1e8, 0)}억` : `${formatFixed(v / 10_000, 0)}만`);
  return (
    <Card title="적용한 세율" meta="2026년 시행 세법 · 출처는 docs/account-tax.md">
      <div className="stocks-table-wrap">
        <table className="stocks-table tax-table tax-rules">
          <thead>
            <tr>
              <th scope="col">항목</th>
              <th scope="col" className="is-left">일반 계좌</th>
              <th scope="col" className="is-left">ISA</th>
              <th scope="col" className="is-left">연금저축</th>
            </tr>
          </thead>
          <tbody>
            <tr>
              <th scope="row">분배금</th>
              <td className="is-left">받을 때 배당소득세 {pct(withLocal(r.dividend))}</td>
              <td className="is-left">계좌 안에서 미루고 만기에 정산</td>
              <td className="is-left">받을 때까지 미룸</td>
            </tr>
            <tr>
              <th scope="row">국내주식형 매매차익</th>
              <td className="is-left">비과세</td>
              <td className="is-left">순이익에서 빠짐(손실은 통산)</td>
              <td className="is-left">받을 때 과세</td>
            </tr>
            <tr>
              <th scope="row">해외주식형·채권형 매매차익</th>
              <td className="is-left">팔 때 배당소득세 {pct(withLocal(r.dividend))}(과표기준가 기준)</td>
              <td className="is-left">순이익에 들어감</td>
              <td className="is-left">받을 때 과세</td>
            </tr>
            <tr>
              <th scope="row">끝낼 때</th>
              <td className="is-left">금융소득 연 {won(r.comprehensive)} 넘으면 종합과세</td>
              <td className="is-left">
                순이익 {won(r.isa.exempt)}(서민형 {won(r.isa.exemptCommoner)}) 비과세, 넘는 몫 {pct(withLocal(r.isa.rate))} 분리과세.
                {' '}{r.isa.minYears}년 안에 해지하면 {pct(withLocal(r.dividend))}
              </td>
              <td className="is-left">
                연금 {pct(withLocal(p.annuity.under70))}·{pct(withLocal(p.annuity.from70))}·{pct(withLocal(p.annuity.from80))}(나이),
                {' '}연 {won(p.separateLimit)} 넘으면 {pct(withLocal(p.other))}. 해지 {pct(withLocal(p.other))}. 공제 안 받은 납입금은 비과세
              </td>
            </tr>
            <tr>
              <th scope="row">한도</th>
              <td className="is-left">없음</td>
              <td className="is-left">연 {won(r.isa.annual)}(이월), 총 {won(r.isa.total)}</td>
              <td className="is-left">연 {won(p.annual)}(IRP 합산)</td>
            </tr>
            <tr>
              <th scope="row">세액공제</th>
              <td className="is-left">없음</td>
              <td className="is-left">만기 자금 연금 이전 시 이전액의 {pct(p.transferShare)}(최대 {won(p.transferCap)}) 한도 추가</td>
              <td className="is-left">
                연 {won(p.creditBase)}까지 {pct(withLocal(p.creditRate))}(총급여 {won(p.creditWage)} 이하) 또는 {pct(withLocal(p.creditRateHigh))},
                {' '}낼 소득세 안에서만
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <ul className="tax-notes">
        <li>반영한 개정: 금융투자소득세 폐지(2024년 12월 국회 통과)로 국내주식형 매매차익 비과세가 그대로입니다.</li>
        <li>
          반영하지 않은 것: 2027년 1월 가입분부터의 생산적금융 ISA(국내 자산 전용, 이자·배당 비과세), 청년의 퇴직연금(IRP) 공제율
          15%, 2026년 7월부터 연금계좌 인출 때 빼 주는 외국납부세액, 고배당기업 배당 분리과세(상장사 직접 배당, ETF 분배금 아님),
          건강보험료, 수수료·총보수·환율.
        </li>
        <li>근로소득의 결정세액은 근로소득공제·본인 공제·국민연금·근로소득세액공제·표준세액공제만 넣은 추정입니다. 부양가족·카드 공제 등이 있으면 더 적습니다.</li>
      </ul>
    </Card>
  );
}
