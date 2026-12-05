import { type CSSProperties, type KeyboardEvent, type ReactNode, useEffect, useRef } from 'react';
import { CARD_LABELS } from '../lib/cardLabels.ts';
import {
  arrangeUnits,
  cardPrefsStore,
  type CardPrefs,
  type DropPlace,
  isCustomized,
  moveUnit,
  NO_CARD_PREFS,
  stepUnit,
  withMember,
} from '../lib/cardLayout.ts';
import { type CardSlotControls, CardSlotContext } from '../lib/cardSlot.ts';
import { type CardKey, GRID_PAGES, type GridPageId, type Slot } from '../lib/layoutConfig.ts';
import { usePointerDrag } from '../lib/usePointerDrag.ts';
import { useStore } from '../lib/useCached.ts';

interface Props<P extends GridPageId> {
  page: P;
  /** Every card the page can place; GRID_PAGES[page] decides which appear and where. */
  cards: Readonly<Record<CardKey<P>, ReactNode>>;
}

/** A card being dragged by its handle: its unit, its column and where it would drop. */
interface Drag {
  unit: string;
  column: number;
  target: { unit: string; place: DropPlace } | null;
}

const orderStyle = (order: number | undefined): CSSProperties | undefined =>
  order === undefined ? undefined : ({ '--slot-order': order } as CSSProperties);

function cardsOf(slot: Slot<string>): string[] {
  if (typeof slot === 'string') return [slot];
  if ('card' in slot) return [slot.card];
  return slot.row.map((cell) => (typeof cell === 'string' ? cell : cell.card));
}

/** A slot's id in the saved order: its card, or its row's cards. */
function unitOf(slot: Slot<string>): string {
  return typeof slot !== 'string' && 'row' in slot ? `row:${cardsOf(slot).join('+')}` : (cardsOf(slot)[0] as string);
}

/**
 * Places a page's cards on the 12-column page grid as layoutConfig.ts says, in the order, visibility
 * and folding the owner saved on this device; hidden cards wait in a row under the grid.
 */
export function PageLayout<P extends GridPageId>({ page, cards }: Props<P>) {
  const lookup = cards as Readonly<Record<string, ReactNode>>;
  const labels = CARD_LABELS[page] as Readonly<Record<string, string>>;
  const store = cardPrefsStore(page);
  const prefs = useStore(store);
  const hidden = new Set(prefs.hidden);
  const columns = GRID_PAGES[page].columns.map((column) => {
    const bySlot = new Map(column.slots.map((slot) => [unitOf(slot), slot] as const));
    const units = arrangeUnits([...bySlot.keys()], prefs.order);
    const visible = units.filter((unit) => cardsOf(bySlot.get(unit) as Slot<string>).some((card) => !hidden.has(card)));
    return { span: column.span, bySlot, units, visible };
  });
  const pageCards = columns.flatMap((column) => [...column.bySlot.values()].flatMap(cardsOf));
  const hiddenCards = pageCards.filter((card) => hidden.has(card));

  const update = (change: (prefs: CardPrefs) => CardPrefs) => store.set(change(store.get()));
  const reorder = (column: number, next: (order: readonly string[], units: readonly string[], visible: readonly string[]) => readonly string[]) => {
    const { units, visible } = columns[column] as (typeof columns)[number];
    update((now) => ({ ...now, order: next(now.order, units, visible) }));
  };

  // A handle moved with the keyboard keeps focus after its card moved in the DOM.
  const refocus = useRef<string | null>(null);
  useEffect(() => {
    if (refocus.current === null) return;
    document.querySelector<HTMLElement>(`[data-unit="${CSS.escape(refocus.current)}"] .card-drag`)?.focus();
    refocus.current = null;
  });

  const pointer = usePointerDrag<Drag>({
    threshold: 4,
    axis: 'distance',
    capture: 'down',
    onMove(drag, event) {
      const element = document.elementFromPoint(event.clientX, event.clientY)?.closest<HTMLElement>('[data-unit]');
      const unit = element?.dataset.unit;
      if (element == null || unit === undefined || unit === drag.data.unit || element.dataset.column !== String(drag.data.column)) {
        return { ...drag.data, target: null };
      }
      const box = element.getBoundingClientRect();
      return { ...drag.data, target: { unit, place: event.clientY < box.top + box.height / 2 ? 'before' : 'after' } };
    },
    onEnd(drag) {
      const { unit, column, target } = drag.data;
      if (!drag.moved || target === null) return;
      reorder(column, (order, units) => moveUnit(order, units, unit, target.unit, target.place));
    },
  });
  const dragging = pointer.drag?.moved ? pointer.drag.data : null;

  function controlsOf(card: string, unit: string, column: number): CardSlotControls {
    return {
      label: labels[card] ?? card,
      collapsed: prefs.collapsed.includes(card),
      setCollapsed: (on) => update((now) => ({ ...now, collapsed: withMember(now.collapsed, card, on) })),
      hide: () => update((now) => ({ ...now, hidden: withMember(now.hidden, card, true) })),
      handle: {
        onPointerDown(event) {
          if (pointer.start(event, () => ({ unit, column, target: null }))) event.preventDefault();
        },
        onKeyDown(event: KeyboardEvent<HTMLElement>) {
          if (event.key !== 'ArrowUp' && event.key !== 'ArrowDown') return;
          event.preventDefault();
          refocus.current = unit;
          reorder(column, (order, units, visible) => stepUnit(order, units, visible, unit, event.key === 'ArrowUp' ? -1 : 1));
        },
      },
    };
  }

  function dropClass(unit: string): string | undefined {
    if (dragging === null) return undefined;
    if (dragging.unit === unit) return 'is-dragging';
    if (dragging.target?.unit === unit) return `is-drop-${dragging.target.place}`;
    return undefined;
  }

  function renderCard(slot: string | { card: string; order?: number }, unit: string, column: number, top: boolean): ReactNode {
    const name = typeof slot === 'string' ? slot : slot.card;
    if (hidden.has(name)) return null;
    return (
      <div
        key={name}
        className={['layout-slot', top && dropClass(unit)].filter(Boolean).join(' ')}
        data-slot={name}
        data-unit={top ? unit : undefined}
        data-column={top ? column : undefined}
        style={orderStyle(typeof slot === 'string' ? undefined : slot.order)}
      >
        <CardSlotContext.Provider value={controlsOf(name, unit, column)}>{lookup[name]}</CardSlotContext.Provider>
      </div>
    );
  }

  return (
    <div className="layout">
      <div className={pointer.drag === null ? 'layout-grid' : 'layout-grid is-dragging'}>
        {columns.map((column, index) => (
          // biome-ignore lint/suspicious/noArrayIndexKey: columns have no identity besides their position in the config
          <div key={index} className="layout-col" style={{ '--span': column.span } as CSSProperties}>
            {column.visible.map((unit) => {
              const slot = column.bySlot.get(unit) as Slot<string>;
              if (typeof slot === 'string' || !('row' in slot)) return renderCard(slot, unit, index, true);
              return (
                <div key={unit} className={['layout-row', dropClass(unit)].filter(Boolean).join(' ')} data-unit={unit} data-column={index}>
                  {slot.row.map((cell) => renderCard(cell, unit, index, false))}
                </div>
              );
            })}
          </div>
        ))}
      </div>
      {isCustomized(prefs) && (
        // biome-ignore lint/a11y/useSemanticElements: a fieldset would add form semantics to a row of restore buttons
        <div className="layout-tray" role="group" aria-label="숨긴 카드">
          <span className="layout-tray-title">숨긴 카드 {hiddenCards.length}</span>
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
          <button type="button" className="layout-tray-reset" onClick={() => store.set(NO_CARD_PREFS)}>
            카드 배치 초기화
          </button>
        </div>
      )}
    </div>
  );
}
