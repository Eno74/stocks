import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { type PointerDrag, usePointerDrag } from './usePointerDrag.ts';

const hooks = vi.hoisted(() => ({ cleanups: [] as (() => void)[], setState: vi.fn() }));

// Deliberately never render again: pointer ownership must not depend on state commits.
vi.mock('react', () => ({
  useRef: (value: unknown) => ({ current: value }),
  useState: (value: unknown) => [value, hooks.setState],
  useCallback: (callback: unknown) => callback,
  useEffect: (effect: () => (() => void)) => { hooks.cleanups.push(effect()); },
}));

beforeEach(() => {
  hooks.cleanups = [];
  hooks.setState.mockClear();
});

afterEach(() => {
  for (const cleanup of hooks.cleanups) cleanup();
});

function fire(target: EventTarget, type: string, values: Partial<PointerEvent> = {}) {
  target.dispatchEvent(Object.assign(new Event(type), {
    pointerId: 1, clientX: 0, clientY: 0, isPrimary: true, button: 0, ...values,
  }));
}

function setup(capture: 'down' | 'threshold' = 'threshold', axis: 'distance' | 'y' = 'distance') {
  const document = new EventTarget();
  const target = new EventTarget();
  const captured = new Set<number>();
  const setPointerCapture = vi.fn((id: number) => { captured.add(id); });
  const releasePointerCapture = vi.fn((id: number) => {
    captured.delete(id);
    // Exercise browsers that deliver lost capture synchronously during release.
    fire(target, 'lostpointercapture', { pointerId: id });
  });
  const element = Object.assign(target, {
    ownerDocument: document,
    setPointerCapture,
    releasePointerCapture,
    hasPointerCapture: (id: number) => captured.has(id),
  }) as unknown as Element;
  const onEnd = vi.fn<(drag: PointerDrag<{ from: number; over: number }>) => void>();
  // biome-ignore lint/correctness/useHookAtTopLevel: mocked hooks exercise the synchronous lifecycle without a DOM renderer
  const pointer = usePointerDrag<{ from: number; over: number }>({
    threshold: axis === 'y' ? 4 : 6,
    capture,
    axis,
    onMove: (drag, event) => drag.moved ? { ...drag.data, over: event.clientY } : drag.data,
    onEnd,
  });
  const data = vi.fn(() => ({ from: 0, over: 0 }));
  function down(values: Partial<PointerEvent> = {}) {
    return pointer.start({
      pointerId: 1, clientX: 0, clientY: 0, button: 0, isPrimary: true,
      ...values, currentTarget: element,
    }, data);
  }
  return { pointer, down, data, document, target, onEnd, setPointerCapture, releasePointerCapture };
}

it('keeps plain anchor clicks native and captures only beyond the Euclidean threshold', () => {
  const drag = setup();
  drag.down();
  expect(drag.setPointerCapture).not.toHaveBeenCalled();
  fire(drag.document, 'pointermove', { clientX: 6 });
  expect(drag.setPointerCapture).not.toHaveBeenCalled();
  fire(drag.document, 'pointerup');
  expect(drag.onEnd.mock.calls[0]?.[0].moved).toBe(false);
  expect(drag.pointer.consumeClick({ detail: 1 })).toBe(false);

  drag.down();
  fire(drag.document, 'pointermove', { clientX: 5, clientY: 5 });
  fire(drag.document, 'pointermove', { clientX: 10, clientY: 8 });
  expect(drag.setPointerCapture).toHaveBeenCalledExactlyOnceWith(1);
  fire(drag.document, 'pointerup');
  expect(drag.onEnd.mock.calls[1]?.[0]).toMatchObject({ moved: true, dx: 10, dy: 8, data: { from: 0, over: 8 } });
  expect(drag.releasePointerCapture).toHaveBeenCalledExactlyOnceWith(1);
  expect(drag.pointer.consumeClick({ detail: 1 })).toBe(true);
  expect(drag.pointer.consumeClick({ detail: 1 })).toBe(false);
});

it('captures handles on down and uses a sticky vertical four-pixel threshold before any render', () => {
  const drag = setup('down', 'y');
  drag.down();
  expect(drag.setPointerCapture).toHaveBeenCalledExactlyOnceWith(1);
  fire(drag.document, 'pointermove', { clientX: 100, clientY: 4 });
  fire(drag.document, 'pointerup');
  expect(drag.onEnd.mock.calls[0]?.[0].moved).toBe(false);
  expect(drag.pointer.consumeClick({ detail: 1 })).toBe(false);

  drag.down();
  fire(drag.document, 'pointermove', { clientY: 5 });
  fire(drag.document, 'pointermove', { clientY: 0 });
  fire(drag.document, 'pointerup');
  expect(drag.onEnd.mock.calls[1]?.[0]).toMatchObject({ moved: true, dy: 0 });
  expect(drag.pointer.consumeClick({ detail: 1 })).toBe(true);
  // No React rerender was needed to observe the press or latest move at release.
  expect(drag.pointer.drag).toBeNull();
});

it('finishes an uncaptured press released outside its item and can immediately press again', () => {
  const drag = setup();
  expect(drag.down()).toBe(true);
  fire(drag.document, 'pointerup');
  expect(drag.onEnd).toHaveBeenCalledTimes(1);
  expect(drag.releasePointerCapture).not.toHaveBeenCalled();
  expect(drag.down()).toBe(true);
});

it.each(['pointercancel', 'lostpointercapture'])('cancels on %s without a drop, navigation, or toggle', (type) => {
  const drag = setup('down', 'y');
  drag.down();
  fire(drag.document, 'pointermove', { clientY: 12 });
  fire(type === 'pointercancel' ? drag.document : drag.target, type);
  fire(drag.document, 'pointerup');
  expect(drag.onEnd).not.toHaveBeenCalled();
  expect(drag.releasePointerCapture).toHaveBeenCalledExactlyOnceWith(1);
  expect(drag.pointer.consumeClick({ detail: 1 })).toBe(true);
  expect(drag.down()).toBe(true);
  fire(drag.document, 'pointerup');
  expect(drag.onEnd).toHaveBeenCalledTimes(1);
  expect(drag.pointer.consumeClick({ detail: 1 })).toBe(false);
});

it('also suppresses a cancelled press that never crossed the threshold', () => {
  const drag = setup();
  drag.down();
  fire(drag.document, 'pointercancel');
  expect(drag.onEnd).not.toHaveBeenCalled();
  expect(drag.pointer.consumeClick({ detail: 1 })).toBe(true);
});

it('releases and detaches on unmount without notifying the caller or updating state', () => {
  const drag = setup('down');
  drag.down();
  const writes = hooks.setState.mock.calls.length;
  for (const cleanup of hooks.cleanups) cleanup();
  fire(drag.document, 'pointermove', { clientY: 20 });
  fire(drag.document, 'pointerup');
  expect(drag.releasePointerCapture).toHaveBeenCalledExactlyOnceWith(1);
  expect(drag.onEnd).not.toHaveBeenCalled();
  expect(hooks.setState).toHaveBeenCalledTimes(writes);
});

it('tolerates capture release after the pointer or element has disappeared', () => {
  const drag = setup('down');
  drag.down();
  drag.releasePointerCapture.mockImplementation(() => { throw new Error('detached pointer'); });
  expect(() => { for (const cleanup of hooks.cleanups) cleanup(); }).not.toThrow();
  expect(drag.onEnd).not.toHaveBeenCalled();
});

it('ignores non-primary presses, other buttons, and competing pointer events', () => {
  const drag = setup('down');
  expect(drag.down({ isPrimary: false })).toBe(false);
  expect(drag.down({ button: 2 })).toBe(false);
  expect(drag.data).not.toHaveBeenCalled();
  expect(drag.down()).toBe(true);
  expect(drag.down({ pointerId: 2 })).toBe(false);
  expect(drag.data).toHaveBeenCalledTimes(1);
  fire(drag.document, 'pointermove', { pointerId: 2, clientY: 20 });
  fire(drag.document, 'pointercancel', { pointerId: 2 });
  fire(drag.target, 'lostpointercapture', { pointerId: 2 });
  fire(drag.document, 'pointerup', { pointerId: 2 });
  expect(drag.onEnd).not.toHaveBeenCalled();
  expect(drag.releasePointerCapture).not.toHaveBeenCalled();
  fire(drag.document, 'pointerup');
  expect(drag.onEnd.mock.calls[0]?.[0].moved).toBe(false);
});

it('does not swallow keyboard activation or a fresh pointer click after a drag', () => {
  const drag = setup();
  drag.down();
  fire(drag.document, 'pointermove', { clientY: 10 });
  fire(drag.document, 'pointerup');
  expect(drag.pointer.consumeClick({ detail: 0 })).toBe(false);
  drag.down();
  fire(drag.document, 'pointermove', { clientY: 10 });
  fire(drag.document, 'pointerup');
  // Some browsers do not emit a click after dragging. A new press must reset suppression.
  drag.down();
  fire(drag.document, 'pointerup');
  expect(drag.pointer.consumeClick({ detail: 1 })).toBe(false);
});
