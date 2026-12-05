import { type CSSProperties, type KeyboardEvent, type ReactNode, useEffect, useRef, useSyncExternalStore } from 'react';
import { CARD_LABELS } from '../lib/cardLabels.ts';
import {
  arrangeUnits,
  cardPrefsStore,
  type CardPrefs,
  type DropPlace,
  isCustomized,
  moveUnit,
  NO_CARD_PREFS,
  rowSpans,
  stepUnit,
  withMember,
} from '../lib/cardLayout.ts';
import { type CardSlotControls, CardSlotContext } from '../lib/cardSlot.ts';
import { type CardKey, GRID_PAGES, type GridPage, type GridPageId, PAGE_CARDS, SIZE_SPAN, type Slot } from '../lib/layoutConfig.ts';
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
 * order and each place keeps its size; hidden cards wait in a row under the grid.
 */
export function PageLayout<P extends GridPageId>({ page, cards, statusInHeader = false }: Props<P>) {
  const lookup = cards as Readonly<Record<string, ReactNode>>;
  const labels = CARD_LABELS[page] as Readonly<Record<string, string>>;
  const config = GRID_PAGES[page] as GridPage<string>;
  const store = cardPrefsStore(page);
  const prefs = useStore(store);
  const phone = useSyncExternalStore(subscribePhone, () => matchMedia(PHONE).matches, () => false);
  const hidden = new Set(prefs.hidden);
  const foldDefault = new Set(phone ? config.foldOnPhone ?? [] : []);
  const configCards = config.rows.flatMap((row) => row.flatMap(cardsOf));
  const arranged = arrangeUnits(configCards, prefs.order);
  const shown = (card: string) => !hidden.has(card) && lookup[card] != null && lookup[card] !== false;
  const visible = arranged.filter(shown);
  const hiddenCards = arranged.filter((card) => hidden.has(card));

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
    const folds = foldDefault.has(card);
    return {
      label: labels[card] ?? card,
      collapsed: prefs.collapsed.includes(card) || (folds && !prefs.expanded.includes(card)),
      // A card folded by default on phones remembers being opened; any other card remembers being folded.
      setCollapsed: (on) => update((now) => ({
        ...now,
        collapsed: withMember(now.collapsed, card, on && !folds),
        expanded: withMember(now.expanded, card, !on && folds),
      })),
      hide: () => update((now) => ({ ...now, hidden: withMember(now.hidden, card, true) })),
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
              onClick={() => update((now) => ({ ...now, hidden: withMember(now.hidden, card, false) }))}
            >
              {labels[card] ?? card} <span aria-hidden="true">+</span>
            </button>
          ))}
          <span className="layout-tray-note">눌러서 다시 보이기 · 배치는 이 기기에 저장</span>
          {!statusInHeader && (
            <button type="button" className="layout-tray-reset" onClick={() => store.set(NO_CARD_PREFS)}>
              카드 배치 초기화
            </button>
          )}
        </div>
      )}
    </div>
  );
}

/** A page's hidden-card count and its layout reset, for a header above the page (with `statusInHeader`). */
export function LayoutStatus({ page, count }: { page: GridPageId; count: boolean }) {
  const store = cardPrefsStore(page);
  const prefs = useStore(store);
  const known: readonly string[] = PAGE_CARDS[page];
  return (
    <span className="layout-status">
      {count && <span>숨긴 카드 {prefs.hidden.filter((card) => known.includes(card)).length}</span>}
      <button type="button" className="layout-tray-reset" disabled={!isCustomized(prefs)} onClick={() => store.set(NO_CARD_PREFS)}>
        카드 배치 초기화
      </button>
    </span>
  );
}
