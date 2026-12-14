import { describe, expect, it } from "vitest";
import * as TL from "../stage/timeline";
import { INFRA, MAX_TIES, PRODUCTS, SITES } from "../stage/products";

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
    expect(TL.SIGN_START + TL.SIGN_DUR).toBeLessThanOrEqual(TL.ACTS[1]);
    expect(TL.CORE_START + TL.CORE_BUILD).toBeLessThanOrEqual(TL.ACTS[1]);
    expect(TL.TRACE_START + TL.TRACE_DUR + 0.05 * (INFRA.length - 1)).toBeLessThanOrEqual(TL.ACTS[1] + 0.3);
    expect(TL.BEAM_START).toBeGreaterThanOrEqual(TL.ACTS[1]);
    const lastSlot = Math.max(...PRODUCTS.map((p) => p.slot));
    expect(TL.ringStart(lastSlot) + TL.PRODUCT_RISE).toBeLessThanOrEqual(TL.ACTS[2]);
    expect(TL.SITES_START).toBeGreaterThanOrEqual(TL.ACTS[2]);
    expect(TL.SITES_START + TL.SITE_STEP * (SITES.length - 1) + TL.SITE_BUILD).toBeLessThanOrEqual(TL.STORY_END);
    expect(TL.FLOW_START + TL.FLOW_DUR + 0.12 * (SITES.length - 1)).toBeLessThanOrEqual(TL.STORY_END);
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
    expect(TL.spotlightLocal(TL.STORY_END + TL.SPOT_PERIOD + 1)).toBeCloseTo(1);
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

describe("产品、基础服务和用户场景", () => {
  it("十个产品，H-ZERO 在第一个、在圆心；其余九个各占环上一格", () => {
    expect(PRODUCTS).toHaveLength(10);
    expect(PRODUCTS[0].id).toBe("hzero");
    expect(PRODUCTS[0].slot).toBe(-1);
    const slots = PRODUCTS.slice(1).map((p) => p.slot).sort((a, b) => a - b);
    expect(slots).toEqual([0, 1, 2, 3, 4, 5, 6, 7, 8]);
  });

  it("八种基础服务、四种用户场景；亮起时连到的都是登记过的，不连自己", () => {
    expect(INFRA).toHaveLength(8);
    expect(new Set(INFRA).size).toBe(8);
    expect(SITES).toHaveLength(4);
    const ids = new Set(PRODUCTS.map((p) => p.id));
    for (const p of PRODUCTS) {
      const { infra = [], products = [], sites = [] } = p.ties;
      expect(infra.length + products.length + sites.length).toBeGreaterThan(0);
      expect(infra.length + products.length + sites.length).toBeLessThanOrEqual(MAX_TIES);
      for (const id of infra) expect(INFRA).toContain(id);
      for (const id of sites) expect(SITES).toContain(id);
      for (const id of products) {
        expect(ids.has(id)).toBe(true);
        expect(id).not.toBe(p.id);
      }
    }
  });

  it("图标是不含脚本和外链的矢量图", () => {
    for (const p of PRODUCTS) {
      expect(p.svg.trimStart().startsWith("<svg")).toBe(true);
      expect(p.svg).toContain("viewBox=");
      expect(p.svg).not.toMatch(/<script|<foreignObject|<image|\son[a-z]+=|(?:href|src)="(?:https?:|\/\/)/i);
    }
  });
});
