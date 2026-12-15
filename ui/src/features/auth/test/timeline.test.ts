import { describe, expect, it } from "vitest";
import { msg } from "@/i18n";
import { dotText } from "../stage/wordmark";
import * as TL from "../stage/timeline";

describe("同笔行程的三幕和六个镜头", () => {
  it("每次转场只改变一个标题，停在可订票的结局", () => {
    expect(TL.CUES).toHaveLength(msg.auth.stage.titles.length);
    expect(msg.auth.stage.chapters).toHaveLength(3);
    TL.CUES.forEach((cue, i) => {
      if (i > 0) expect(TL.phase(cue - 0.001)).toBe(i - 1);
      expect(TL.phase(cue)).toBe(i);
    });
    expect(TL.phase(TL.STILL)).toBe(5);
    expect(TL.phase(TL.DURATION)).toBe(5);
  });
  it("环境先接通，模块落座并锁紧后才启动服务", () => {
    expect(TL.journey(0).built).toBe(0);
    expect(TL.journey(5.2)).toMatchObject({ built: 1, dock: 0, boot: 0 });
    expect(TL.journey(7.26)).toMatchObject({ dock: 1, boot: 0 });
    expect(TL.journey(7.86)).toMatchObject({ lock: 1, boot: 0 });
    expect(TL.journey(9.32)).toMatchObject({ boot: 1, office: 0 });
  });
  it("两次按键分开，审批动作在提交后且先于消息入队", () => {
    expect(TL.journey(TL.SUBMIT - 0.01).submitted).toBe(false);
    expect(TL.journey(TL.SUBMIT)).toMatchObject({ submitted: true, approved: false, queued: false, office: 1 });
    expect(TL.journey(TL.APPROVE - 0.01).approved).toBe(false);
    expect(TL.journey(TL.APPROVE)).toMatchObject({ approved: true, queued: false, delivered: false });
    expect(TL.press(TL.SUBMIT, TL.SUBMIT)).toBe(1);
    expect(TL.press(TL.APPROVE, TL.SUBMIT)).toBe(0);
    expect(TL.press(TL.APPROVE, TL.APPROVE)).toBe(1);
  });
  it("带编号的结果依次前进三格，出队后才给员工订票入口", () => {
    expect(TL.journey(17.5)).toMatchObject({ approved: true, queued: true, delivered: false });
    expect([17.5, 18.3, 19, 19.84].map(TL.queuePosition)).toEqual([0, 1, 2, 3]);
    expect(TL.journey(TL.ARRIVE - 0.01)).toMatchObject({ queued: false, delivered: false });
    expect(TL.journey(TL.ARRIVE)).toMatchObject({ queued: false, delivered: true });
    expect(TL.journey(TL.STILL)).toEqual(TL.journey(TL.DURATION));
  });
  it("逐帧因果顺序一致，关节插值不越界", () => {
    for (let i = 0; i < 24 * TL.DURATION; i++) {
      const t = i / 24;
      const x = TL.journey(t);
      if (x.approved) expect(x.submitted).toBe(true);
      if (x.queued || x.delivered) expect(x.approved).toBe(true);
      if (x.delivered) expect(x.queued).toBe(false);
      expect(TL.press(t, TL.APPROVE)).toBeGreaterThanOrEqual(0);
      expect(TL.press(t, TL.APPROVE)).toBeLessThanOrEqual(1);
    }
    expect([1, 2.5, 4].map((t) => TL.ease(t, 2, 3))).toEqual([0, 0.5, 1]);
  });
});
it("原版 HAND INFRA 点阵，保留两个单词间的空格与全部七行", () => {
  const { cols, dots } = dotText("HAND INFRA");
  expect(cols).toBe(56);
  expect(dots).toHaveLength(9 * 5 * 7);
  expect(dots.some((p) => p.col >= 23 && p.col < 27)).toBe(false);
  expect(dots.filter((p) => p.row === 3 && p.col < 5).every((p) => p.on)).toBe(true);
  expect(dots.filter((p) => p.row === 0 && p.col >= 27 && p.col <= 31).map((p) => +p.on)).toEqual([0, 1, 1, 1, 0]);
});
it("汇联易及既有产品标识均为无脚本、无外链的本地 SVG", () => {
  const files = import.meta.glob("../stage/products/*.svg", { query: "?raw", import: "default", eager: true });
  expect(Object.keys(files)).toContain("../stage/products/huilianyi.svg");
  for (const svg of Object.values(files)) {
    expect(svg).toMatch(/^\s*<svg/);
    expect(svg).toContain("viewBox=");
    expect(svg).not.toMatch(/<script|<foreignObject|<image|\son[a-z]+=|(?:href|src)="(?:https?:|\/\/)/i);
  }
});
