// How numbers are set (style.css): fixed-width digits, a unit after the number in small grey type,
// and a change signed '+' or '−' in the colour of its direction (red up, blue down, grey flat).
import { formatSigned, MISSING, toneAt } from '../lib/format.ts';

export interface NumProps {
  /** The number as text, already formatted (lib/format.ts): "412", "14.2", "94,100". */
  text: string;
  /** Unit after it in small grey type: 조, 배, 원. */
  unit?: string;
  className?: string;
}

/** A figure with its unit: 412<small>조</small>. */
export function Num({ text, unit, className }: NumProps) {
  return (
    <span className={className === undefined ? 'num' : `num ${className}`}>
      {text}
      {unit !== undefined && <span className="num-unit">{unit}</span>}
    </span>
  );
}

export interface ChangeProps {
  /** The change; null shows "—". */
  value: number | null;
  /** Decimals shown; the sign and colour follow the rounded value. */
  digits?: 0 | 1 | 2;
  /** Written right after the number in the same type: +1.95%, +0.3%p, +500. */
  unit?: '%' | '%p' | '';
  className?: string;
}

/** A signed change in its direction's colour: +1.95%, −0.31%, 0.00%. */
export function Change({ value, digits = 2, unit = '%', className }: ChangeProps) {
  const classes = `num stock-${toneAt(value, digits)}${className === undefined ? '' : ` ${className}`}`;
  return <span className={classes}>{value === null ? MISSING : `${formatSigned(value, digits)}${unit}`}</span>;
}
