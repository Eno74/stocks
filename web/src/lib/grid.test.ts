import { describe, expect, it } from 'vitest';
import { rowSpans } from './grid.ts';

describe('row spans', () => {
  it('keeps the written sizes while every place shows a card', () => {
    expect(rowSpans([8, 4], [true, true])).toEqual([8, 4]);
    expect(rowSpans([6], [true])).toEqual([6]);
  });

  it('gives the columns of a missing place to the others in proportion', () => {
    expect(rowSpans([8, 4], [true, false])).toEqual([12, null]);
    expect(rowSpans([4, 4, 4], [true, false, true])).toEqual([6, null, 6]);
    expect(rowSpans([6, 4], [false, true])).toEqual([null, 10]);
  });

  it('shows nothing for a row without cards', () => {
    expect(rowSpans([8, 4], [false, false])).toEqual([null, null]);
  });
});
