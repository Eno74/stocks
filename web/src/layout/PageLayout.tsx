import { type CSSProperties, type KeyboardEvent, type ReactNode, useEffect, useRef, useSyncExternalStore } from 'react';
import { CARD_LABELS } from '../lib/cardLabels.ts';
import {
  arrangeUnits,
  cardDefaults,
  cardPrefsStore,
  type CardDefaults,
  type CardPrefs,
  type DropPlace,
  isCustomized,
  isFolded,
  isHidden,
  moveUnit,
  NO_CARD_PREFS,
  rowSpans,
  stepUnit,
  withFolded,
  withHidden,
} from '../lib/cardLayout.ts';
import { type CardSlotControls, CardSlotContext } from '../lib/cardSlot.ts';
import { type CardKey, GRID_PAGES, type GridPage, type GridPageId, PAGE_CARDS, SIZE_SPAN, type Slot } from '../lib/layoutConfig.ts';
import { layoutSheetPage, setLayoutSheet, subscribeLayoutSheet } from '../lib/layoutSheet.ts';
import { usePointerDrag } from '../lib/usePointerDrag.ts';
import { useStore } from '../lib/useCached.ts';

interface Props<P extends GridPageId> {
  page: P;
  /** Every card the page can place; GRID_PAGES[page] decides which appear and where. Null leaves a card out. */
  cards: Readonly<Record<CardKey<P>, ReactNode>>;
  /**
   * The page's header shows the hidden count and the layout reset (LayoutStatus), so the
   * hidden-cards row under the grid only lists the cards.
   */
  statusInHeader?: boolean;
}

/** A card being dragged by its handle and where it would drop. */
interface Drag {
  card: string;
  target: { card: string; place: DropPlace } | null;
}

const PHONE = '(max-width: 640px)';

function subscribePhone(listener: () => void): () => void {
  const query = matchMedia(PHONE);
  query.addEventListener('change', listener);
  return () => query.removeEventListener('change', listener);
}

const cardsOf = (slot: Slot<string>): readonly string[] => ('card' in slot ? [slot.card] : slot.stack);

/**
 * Places a page's cards on the 12-column page grid as layoutConfig.ts says, in the order, visibility
 * and folding the owner saved on this device. The saved order fills the config's places in reading
 * order and each place keeps its size; hidden cards wait in a row under the grid. Below 900px, where
 * cards are not dragged, the page's 배치 편집 sheet (opened from LayoutStatus) moves, hides and folds them.
 */
export function PageLayout<P extends GridPageId>({ page, cards, statusInHeader = false }: Props<P>) {
  const lookup = cards as Readonly<Record<string, ReactNode>>;
  const labels = CARD_LABELS[page] as Readonly<Record<string, string>>;
  const config = GRID_PAGES[page] as GridPage<string>;
  const store = cardPrefsStore(page);
  const prefs = useStore(store);
  const phone = useSyncExternalStore(subscribePhone, () => matchMedia(PHONE).matches, () => false);
  const sheetOpen = useSyncExternalStore(subscribeLayoutSheet, layoutSheetPage, () => null) === page;
  const defaults = cardDefaults(config, phone);
  const configCards = config.rows.flatMap((row) => row.flatMap(cardsOf));
  const arranged = arrangeUnits(configCards, prefs.order);
  // A card the page renders as null does not apply here (a US-only card on a domestic symbol).
  const applies = (card: string) => lookup[card] != null && lookup[card] !== false;
  const shown = (card: string) => !isHidden(prefs, defaults, card) && applies(card);
  const visible = arranged.filter(shown);
  const hiddenCards = arranged.filter((card) => applies(card) && isHidden(prefs, defaults, card));

  let place = 0;
  const rows = config.rows.map((row) => {
    const cells = row.map((slot) => cardsOf(slot).map(() => arranged[place++] as string).filter(shown));
    const spans = rowSpans(row.map((slot) => SIZE_SPAN[slot.size]), cells.map((cell) => cell.length > 0));
    return cells.map((cell, index) => ({ cell, span: spans[index] }));
  });

  const update = (change: (prefs: CardPrefs) => CardPrefs) => store.set(change(store.get()));

  // A handle moved with the keyboard keeps focus after its card moved in the DOM.
  const refocus = useRef<string | null>(null);
  useEffect(() => {
    if (refocus.current === null) return;
    document.querySelector<HTMLElement>(`[data-page="${page}"][data-unit="${CSS.escape(refocus.current)}"] .card-drag`)?.focus();
    refocus.current = null;
  });

  const pointer = usePointerDrag<Drag>({
    threshold: 4,
    axis: 'distance',
    capture: 'down',
    onMove(drag, event) {
      const element = document.elementFromPoint(event.clientX, event.clientY)?.closest<HTMLElement>('[data-unit]');
      const card = element?.dataset.unit;
      if (element == null || card === undefined || card === drag.data.card || element.dataset.page !== page) {
        return { ...drag.data, target: null };
      }
      const box = element.getBoundingClientRect();
      return { ...drag.data, target: { card, place: event.clientY < box.top + box.height / 2 ? 'before' : 'after' } };
    },
    onEnd(drag) {
      const { card, target } = drag.data;
      if (!drag.moved || target === null) return;
      update((now) => ({ ...now, order: moveUnit(now.order, arranged, card, target.card, target.place) }));
    },
  });
  const dragging = pointer.drag?.moved ? pointer.drag.data : null;

  function controlsOf(card: string): CardSlotControls {
    return {
      label: labels[card] ?? card,
      collapsed: isFolded(prefs, defaults, card),
      setCollapsed: (on) => update((now) => withFolded(now, defaults, card, on)),
      hide: () => update((now) => withHidden(now, defaults, card, true)),
      handle: {
        onPointerDown(event) {
          if (pointer.start(event, () => ({ card, target: null }))) event.preventDefault();
        },
        onKeyDown(event: KeyboardEvent<HTMLElement>) {
          if (event.key !== 'ArrowUp' && event.key !== 'ArrowDown') return;
          event.preventDefault();
          refocus.current = card;
          update((now) => ({ ...now, order: stepUnit(now.order, arranged, visible, card, event.key === 'ArrowUp' ? -1 : 1) }));
        },
      },
    };
  }

  function dropClass(card: string): string | undefined {
    if (dragging === null) return undefined;
    if (dragging.card === card) return 'is-dragging';
    if (dragging.target?.card === card) return `is-drop-${dragging.target.place}`;
    return undefined;
  }

  return (
    <div className="layout">
      <div className={pointer.drag === null ? 'layout-grid' : 'layout-grid is-dragging'}>
        {rows.map((cells, rowIndex) => cells.some(({ cell }) => cell.length > 0) && (
          // biome-ignore lint/suspicious/noArrayIndexKey: rows and places have no identity besides their position in the config
          <div key={rowIndex} className="layout-row">
            {cells.map(({ cell, span }, index) => cell.length > 0 && (
              // biome-ignore lint/suspicious/noArrayIndexKey: see above
              <div key={index} className="layout-cell" style={{ '--span': span } as CSSProperties}>
                {cell.map((card) => (
                  <div
                    key={card}
                    className={['layout-slot', dropClass(card)].filter(Boolean).join(' ')}
                    data-slot={card}
                    data-unit={card}
                    data-page={page}
                  >
                    <CardSlotContext.Provider value={controlsOf(card)}>{lookup[card]}</CardSlotContext.Provider>
                  </div>
                ))}
              </div>
            ))}
          </div>
        ))}
      </div>
      {(hiddenCards.length > 0 || (!statusInHeader && isCustomized(prefs))) && (
        // biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a row of restore buttons
        <div className="layout-tray" role="group" aria-label="숨긴 카드">
          <span className="layout-tray-title">숨긴 카드{statusInHeader ? '' : ` ${hiddenCards.length}`}</span>
          {hiddenCards.map((card) => (
            <button
              key={card}
              type="button"
              className="layout-tray-chip"
              aria-label={`${labels[card] ?? card} 다시 보이기`}
              onClick={() => update((now) => withHidden(now, defaults, card, false))}
            >
              {labels[card] ?? card} <span aria-hidden="true">+</span>
            </button>
          ))}
          <span className="layout-tray-note">눌러서 다시 보이기 · 배치는 이 기기에 저장</span>
          {!statusInHeader && (
            <button type="button" className="layout-tray-reset" disabled={!isCustomized(prefs)} onClick={() => store.set(NO_CARD_PREFS)}>
              카드 배치 초기화
            </button>
          )}
        </div>
      )}
      {sheetOpen && (
        <LayoutSheet
          cards={arranged.filter(applies)}
          arranged={arranged}
          labels={labels}
          prefs={prefs}
          defaults={defaults}
          update={update}
          onReset={() => store.set(NO_CARD_PREFS)}
        />
      )}
    </div>
  );
}

/**
 * 배치 편집: the page's cards in reading order, each with up/down, show and fold, for screens where the
 * cards are not dragged. A modal dialog; Escape or 닫기 closes it.
 */
function LayoutSheet({ cards, arranged, labels, prefs, defaults, update, onReset }: {
  cards: readonly string[];
  arranged: readonly string[];
  labels: Readonly<Record<string, string>>;
  prefs: CardPrefs;
  defaults: CardDefaults;
  update(change: (prefs: CardPrefs) => CardPrefs): void;
  onReset(): void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const element = dialog.current;
    if (element === null) return;
    if (!element.open) element.showModal();
    return () => element.close();
  }, []);
  const move = (card: string, target: string, place: DropPlace) =>
    update((now) => ({ ...now, order: moveUnit(now.order, arranged, card, target, place) }));

  return (
    <dialog ref={dialog} className="layout-sheet" aria-labelledby="layout-sheet-h" onClose={() => setLayoutSheet(null)}>
      <header className="layout-sheet-head">
        <h2 id="layout-sheet-h">배치 편집</h2>
        <span className="layout-sheet-note">이 기기에 저장</span>
      </header>
      <ol className="layout-sheet-list">
        {cards.map((card, index) => {
          const label = labels[card] ?? card;
          const before = cards[index - 1];
          const after = cards[index + 1];
          const hidden = isHidden(prefs, defaults, card);
          return (
            <li key={card} className={hidden ? 'is-hidden' : undefined}>
              <span className="layout-sheet-name">{label}</span>
              <span className="layout-sheet-moves">
                <button type="button" className="layout-sheet-move" aria-label={`${label} 위로`} disabled={before === undefined}
                  onClick={() => before !== undefined && move(card, before, 'before')}>
                  <svg viewBox="0 0 16 16" aria-hidden="true"><path d="M4 10l4-4 4 4" /></svg>
                </button>
                <button type="button" className="layout-sheet-move" aria-label={`${label} 아래로`} disabled={after === undefined}
                  onClick={() => after !== undefined && move(card, after, 'after')}>
                  <svg viewBox="0 0 16 16" aria-hidden="true"><path d="M4 6l4 4 4-4" /></svg>
                </button>
              </span>
              <label className="layout-sheet-toggle">
                <input type="checkbox" checked={!hidden} onChange={(event) => update((now) => withHidden(now, defaults, card, !event.target.checked))} />
                보이기
              </label>
              <label className="layout-sheet-toggle">
                <input type="checkbox" checked={isFolded(prefs, defaults, card)} disabled={hidden}
                  onChange={(event) => update((now) => withFolded(now, defaults, card, event.target.checked))} />
                접기
              </label>
            </li>
          );
        })}
      </ol>
      <footer className="layout-sheet-foot">
        <button type="button" className="layout-tray-reset" disabled={!isCustomized(prefs)} onClick={onReset}>카드 배치 초기화</button>
        <button type="button" className="pill" onClick={() => dialog.current?.close()}>닫기</button>
      </footer>
    </dialog>
  );
}

/**
 * A page's hidden-card count and its layout reset, for a header above the page (with `statusInHeader`).
 * Below 900px the reset gives way to 배치 편집, which opens the page's sheet.
 */
export function LayoutStatus({ page, count }: { page: GridPageId; count: boolean }) {
  const store = cardPrefsStore(page);
  const prefs = useStore(store);
  const defaults = cardDefaults(GRID_PAGES[page] as GridPage<string>, false);
  const known: readonly string[] = PAGE_CARDS[page];
  return (
    <span className="layout-status">
      {count && <span>숨긴 카드 {known.filter((card) => isHidden(prefs, defaults, card)).length}</span>}
      <button type="button" className="layout-tray-reset" disabled={!isCustomized(prefs)} onClick={() => store.set(NO_CARD_PREFS)}>
        카드 배치 초기화
      </button>
      <button type="button" className="layout-tray-reset layout-edit" onClick={() => setLayoutSheet(page)}>
        배치 편집
      </button>
    </span>
  );
}
