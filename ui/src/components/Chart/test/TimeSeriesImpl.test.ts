// 折线图（DESIGN.md 5.19）：前后都没有值的点单独画圆点，不然只有一天有数据时图是空的。
import { expect, it } from "vitest";
import { lonePoints } from "../TimeSeriesImpl";

it("只标出连不成线的点", () => {
  expect(lonePoints([null, 7])).toEqual([false, true]);
  expect(lonePoints([3, null, 0, null, 5, 6])).toEqual([true, false, true, false, false, false]);
  expect(lonePoints([1, 2, 3])).toEqual([false, false, false]);
  expect(lonePoints([null, null])).toEqual([false, false]);
});
