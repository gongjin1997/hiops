import { describe, expect, it } from "vitest";
import { fitColumns } from "../fitColumns";

// 交付工程列表的列（ProjectsPage）：名称自适应，其余固定宽度
const projectCols = [
  { key: "name" },
  { key: "scenario", width: 112 },
  { key: "ver", width: 128 },
  { key: "stage", width: 210 },
  { key: "status", width: 112 },
  { key: "creator", width: 120 },
  { key: "at", width: 176 },
  { key: "ops", width: 180 },
];
const total = (r: ReturnType<typeof fitColumns>) => r.visible.reduce((a, k) => a + (r.widths[k] ?? 0), 0);

describe("fitColumns", () => {
  it("1920 宽（内容区约 1660）：全部原宽度，名称列分剩余空间，不滚动", () => {
    const r = fitColumns(projectCols, 1660);
    expect(r.visible).toHaveLength(8);
    expect(r.hidden).toEqual([]);
    expect(r.scrollX).toBeUndefined();
    expect(r.widths.name).toBeUndefined();
    expect(r.widths.at).toBe(176);
  });

  it("1440 宽（内容区约 1186）：按比例压缩，不收列、不滚动", () => {
    const r = fitColumns(projectCols, 1186);
    expect(r.hidden).toEqual([]);
    expect(r.scrollX).toBeUndefined();
    expect(total(r)).toBeLessThanOrEqual(1186);
    expect(r.widths.ops).toBe(180 + 24); // 操作列不压缩，补末列内边距
    expect(r.widths.at).toBeGreaterThanOrEqual(Math.round(176 * 0.8));
  });

  it("1280 宽（内容区约 1026）：从右往左收起次要列，名称列和操作列保留，不滚动", () => {
    const r = fitColumns(projectCols, 1026);
    expect(r.visible[0]).toBe("name");
    expect(r.visible).toContain("ops");
    expect(r.hidden).toEqual(["at"]);
    expect(r.scrollX).toBeUndefined();
    expect(total(r)).toBeLessThanOrEqual(1026);
  });

  it("priority 3 的列先收起，priority 1 的列不收起", () => {
    const cols = [{ key: "name" }, { key: "a", width: 300, priority: 1 as const }, { key: "b", width: 300, priority: 3 as const }, { key: "c", width: 300 }];
    const r = fitColumns(cols, 800);
    expect(r.hidden).toEqual(["b"]);
    expect(r.visible).toEqual(["name", "a", "c"]);
  });

  it("保留的列都放不下时才横向滚动", () => {
    const r = fitColumns([{ key: "name" }, { key: "ops", width: 400 }], 500);
    expect(r.scrollX).toBe(200 + 400 + 24);
  });

  it("时间列（keepWidth）放不下时也不压缩，先压别的列", () => {
    const cols = [{ key: "name" }, { key: "a", width: 300 }, { key: "t", width: 188, keepWidth: true }, { key: "ops", width: 120 }];
    const r = fitColumns(cols, 800);
    expect(r.hidden).toEqual([]);
    expect(r.widths.t).toBe(188);
    expect(r.widths.a).toBeLessThan(300);
    expect(total(r)).toBeLessThanOrEqual(800);
  });

  it("首列是固定宽度时补上外侧多出的内边距", () => {
    const r = fitColumns([{ key: "time", width: 188, keepWidth: true }, { key: "what" }, { key: "ops", width: 80 }], 1200);
    expect(r.widths.time).toBe(188 + 12);
  });

  it("还没量到宽度时原样返回", () => {
    const r = fitColumns(projectCols, 0);
    expect(r.visible).toHaveLength(8);
    expect(r.widths).toEqual({});
  });

  it("选择列的宽度计入", () => {
    const r = fitColumns(projectCols, 1100, 48);
    expect(total(r) + 48).toBeLessThanOrEqual(1100);
  });
});
