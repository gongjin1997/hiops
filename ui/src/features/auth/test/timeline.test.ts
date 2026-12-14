import { describe, expect, it } from "vitest";
import * as TL from "../stage/timeline";
import { INFRA, PRODUCTS } from "../stage/products";

describe("登录页动画的时间线", () => {
  it("三幕依次出现，讲完返回 3", () => {
    expect(TL.actAt(0)).toBe(0);
    expect(TL.actAt(TL.ACTS[1] - 0.01)).toBe(0);
    expect(TL.actAt(TL.ACTS[1])).toBe(1);
    expect(TL.actAt(TL.ACTS[2])).toBe(2);
    expect(TL.actAt(TL.STORY_END)).toBe(3);
  });

  it("每一幕的东西都在这一幕里出现，讲完之前全部就位", () => {
    expect(TL.INFRA_START).toHaveLength(INFRA.length);
    for (const s of TL.INFRA_START) {
      expect(s).toBeGreaterThanOrEqual(TL.ACTS[0]);
      expect(s + TL.INFRA_BUILD).toBeLessThanOrEqual(TL.ACTS[1]);
    }
    expect(TL.BEAM_START).toBeGreaterThanOrEqual(TL.ACTS[1]);
    expect(TL.ringStart(PRODUCTS.length - 2) + TL.PRODUCT_RISE).toBeLessThanOrEqual(TL.ACTS[2]);
    expect(TL.USERS_START).toBeGreaterThanOrEqual(TL.ACTS[2]);
    expect(TL.FLOW_START + TL.FLOW_DUR).toBeLessThanOrEqual(TL.STORY_END);
  });

  it("讲完之后从 H-ZERO 开始轮流亮起，强度在进出时渐变", () => {
    const n = PRODUCTS.length;
    expect(TL.spotlightAt(TL.STORY_END - 0.1, n)).toBe(-1);
    expect(TL.spotlightAt(TL.STORY_END, n)).toBe(0);
    expect(TL.spotlightAt(TL.STORY_END + TL.SPOT_PERIOD * 1.5, n)).toBe(1);
    expect(TL.spotlightAt(TL.STORY_END + TL.SPOT_PERIOD * n, n)).toBe(0);
    expect(TL.spotlightLevel(TL.STORY_END - 1)).toBe(0);
    expect(TL.spotlightLevel(TL.STORY_END)).toBe(0);
    expect(TL.spotlightLevel(TL.STORY_END + TL.SPOT_PERIOD / 2)).toBe(1);
  });

  it("缓动函数从 0 到 1", () => {
    for (const f of [TL.easeOutCubic, TL.easeInOutCubic, TL.easeOutBack]) {
      expect(f(0)).toBeCloseTo(0);
      expect(f(1)).toBeCloseTo(1);
    }
    expect(TL.progress(1, 2, 1)).toBe(0);
    expect(TL.progress(2.5, 2, 1)).toBe(0.5);
    expect(TL.progress(9, 2, 1)).toBe(1);
  });
});

describe("产品图标", () => {
  it("十个产品，H-ZERO 在第一个；图标是不含脚本和外链的 SVG", () => {
    expect(PRODUCTS).toHaveLength(10);
    expect(PRODUCTS[0].id).toBe("hzero");
    for (const p of PRODUCTS) {
      expect(p.svg.trimStart().startsWith("<svg")).toBe(true);
      expect(p.svg).toContain("viewBox=");
      expect(p.svg).not.toMatch(/<script|<foreignObject|\son[a-z]+=|(?:href|src)="(?:https?:|\/\/)/i);
    }
  });
});
