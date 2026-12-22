// A stock named on the auto-trading screens and the home's 자동매매 현황, linked to its analysis screen.
import { Fragment, type MouseEvent, type ReactNode } from 'react';
import { openScreen } from '../lib/historyEntry.ts';
import { splitSymbols, symbolText } from './stockNames.ts';
import { analysisHash } from './stocks.ts';

/** A real link (Tab, Enter, a new tab); a plain press opens the screen from its top and back returns here. */
export function AnalysisLink({ href, children }: { href: string; children: ReactNode }) {
  const onClick = (event: MouseEvent) => {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    openScreen(href);
  };
  return <a className="stock-link" href={href} onClick={onClick}>{children}</a>;
}

/** "가람 미국대형주(0DTF01)", a link when the symbol has an analysis screen (`market`: where it is listed, when known). */
export function StockLink({ symbol, names, market }: {
  symbol: string;
  names: ReadonlyMap<string, string>;
  market?: 'KR' | 'US';
}) {
  const href = analysisHash(symbol, market);
  const text = symbolText(symbol, names);
  return href === null ? text : <AnalysisLink href={href}>{text}</AnalysisLink>;
}

/** A line of text with each of symbols it names (as symbolText writes them) linked. */
export function LinkedText({ text, symbols, names }: {
  text: string;
  symbols: readonly string[];
  names: ReadonlyMap<string, string>;
}) {
  return splitSymbols(text, symbols, names).map((part, i) => (
    // biome-ignore lint/suspicious/noArrayIndexKey: the parts of one line keep their order
    <Fragment key={i}>{typeof part === 'string' ? part : <StockLink symbol={part.symbol} names={names} />}</Fragment>
  ));
}
