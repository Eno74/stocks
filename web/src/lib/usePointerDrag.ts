import { useCallback, useEffect, useRef, useState } from 'react';

export interface PointerDrag<T> {
  data: T;
  pointerId: number;
  startX: number;
  startY: number;
  dx: number;
  dy: number;
  moved: boolean;
}

interface Options<T> {
  threshold: number;
  axis: 'distance' | 'y';
  capture: 'down' | 'threshold';
  onMove: (drag: PointerDrag<T>, event: PointerEvent) => T;
  onEnd: (drag: PointerDrag<T>) => void;
}

interface Press {
  pointerId: number;
  button: number;
  isPrimary: boolean;
  clientX: number;
  clientY: number;
  currentTarget: Element;
}

interface Active<T> {
  drag: PointerDrag<T>;
  target: Element;
  detach: () => void;
}

/** Owns one pointer, not the caller's hit testing or drop behavior. */
export function usePointerDrag<T>(options: Options<T>) {
  const latest = useRef(options);
  latest.current = options;
  const active = useRef<Active<T> | null>(null);
  const suppressClick = useRef(false);
  const [drag, setDrag] = useState<PointerDrag<T> | null>(null);
  const clear = useCallback((): Active<T> | null => {
    const press = active.current;
    // Releasing capture can synchronously dispatch lostpointercapture.
    active.current = null;
    if (press === null) return null;
    press.detach();
    try {
      if (press.target.hasPointerCapture(press.drag.pointerId)) {
        press.target.releasePointerCapture(press.drag.pointerId);
      }
    } catch {
      // The pointer or its element may already have disappeared during unmount.
    }
    return press;
  }, []);

  useEffect(() => () => {
    clear();
  }, [clear]);

  function start(event: Press, data: () => T): boolean {
    if (active.current !== null || event.button !== 0 || !event.isPrimary) return false;
    const target = event.currentTarget;
    const document = target.ownerDocument;
    const initial: PointerDrag<T> = {
      data: data(), pointerId: event.pointerId,
      startX: event.clientX, startY: event.clientY, dx: 0, dy: 0, moved: false,
    };

    function move(event: PointerEvent) {
      const press = active.current;
      if (press === null || event.pointerId !== press.drag.pointerId) return;
      const previous = press.drag;
      const dx = event.clientX - previous.startX;
      const dy = event.clientY - previous.startY;
      const config = latest.current;
      const distance = config.axis === 'y' ? Math.abs(dy) : Math.hypot(dx, dy);
      const next = { ...previous, dx, dy, moved: previous.moved || distance > config.threshold };
      if (next.moved && !previous.moved && config.capture === 'threshold') {
        // Start links must retain native anchor clicks until the threshold is crossed.
        target.setPointerCapture(next.pointerId);
      }
      next.data = config.onMove(next, event);
      press.drag = next;
      setDrag(next);
    }

    function finish(event: PointerEvent) {
      if (active.current === null || event.pointerId !== active.current.drag.pointerId) return;
      const press = clear();
      if (press === null) return;
      suppressClick.current = press.drag.moved;
      setDrag(null);
      latest.current.onEnd(press.drag);
    }

    function cancel(event: PointerEvent) {
      if (active.current === null || event.pointerId !== active.current.drag.pointerId) return;
      clear();
      suppressClick.current = true;
      setDrag(null);
    }

    function lostCapture(event: Event) {
      cancel(event as PointerEvent);
    }

    active.current = {
      drag: initial,
      target,
      detach() {
        document.removeEventListener('pointermove', move);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', cancel);
        target.removeEventListener('lostpointercapture', lostCapture);
      },
    };
    // Document listeners also finish an uncaptured link press released outside its item.
    document.addEventListener('pointermove', move);
    document.addEventListener('pointerup', finish);
    document.addEventListener('pointercancel', cancel);
    target.addEventListener('lostpointercapture', lostCapture);
    suppressClick.current = false;
    if (latest.current.capture === 'down') target.setPointerCapture(event.pointerId);
    setDrag(initial);
    return true;
  }

  function consumeClick(event: { detail: number }): boolean {
    const suppressed = suppressClick.current && event.detail !== 0;
    suppressClick.current = false;
    return suppressed;
  }

  return { drag, start, consumeClick };
}
