// 状态点与状态标签回归（DESIGN.md 4.1、5.11）：
// 1. StatusDot 保留组件库 Badge 状态类名，配合 overrides.css 呈现五态形状；
// 2. StatusTag 渲染胶囊形、字重 600 与深一档文字色类名，且五态文字/浅底对比度全部达到 WCAG AA (≥ 4.5:1)。
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { tokens } from "@/design/tokens";
import { StatusDot, StatusTag } from "../Status";
import s from "../display.module.css";

afterEach(cleanup);

function luminance(hex: string): number {
  const [r, g, b] = [1, 3, 5].map((i) => {
    const v = Number.parseInt(hex.slice(i, i + 2), 16) / 255;
    return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
  }) as [number, number, number];
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrastRatio(fg: string, bg: string): number {
  const l1 = luminance(fg);
  const l2 = luminance(bg);
  return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
}

describe("StatusDot 与 StatusTag（DESIGN.md 5.11）", () => {
  it("StatusDot 五种类别均输出对应 Badge 状态类名与可见文字", () => {
    const cases = [
      ["neutral", "未开始", "ant-badge-status-default"],
      ["success", "成功", "ant-badge-status-success"],
      ["warning", "待处理", "ant-badge-status-warning"],
      ["error", "失败", "ant-badge-status-error"],
      ["processing", "进行中", "ant-badge-status-processing"],
    ] as const;

    const { container } = render(
      <>
        {cases.map(([tone, label]) => (
          <StatusDot key={tone} tone={tone}>{label}</StatusDot>
        ))}
      </>,
    );

    for (const [, label, dotClass] of cases) {
      expect(screen.getByText(label)).toBeTruthy();
      expect(container.querySelector(`.ant-badge-status-dot.${dotClass}`)).toBeTruthy();
    }
  });

  it("StatusTag 带胶囊与各状态文字色类，无图标时加紧凑对称内边距类，五态对比度均 ≥ 4.5:1", () => {
    render(
      <>
        <StatusTag tone="success">成功</StatusTag>
        <StatusTag tone="warning">待处理</StatusTag>
        <StatusTag tone="error">失败</StatusTag>
        <StatusTag tone="processing">进行中</StatusTag>
        <StatusTag tone="neutral" icon={false}>自定义</StatusTag>
      </>,
    );

    const checkTag = (text: string, toneClass: string, hasIcon: boolean) => {
      const tag = screen.getByText(text).closest(".ant-tag") as HTMLElement;
      expect(tag).toBeTruthy();
      expect(tag.classList.contains(s.statusTag)).toBe(true);
      expect(tag.classList.contains(toneClass)).toBe(true);
      expect(tag.classList.contains(s.statusTagPlain)).toBe(!hasIcon);
      expect(!!tag.querySelector("svg")).toBe(hasIcon);
    };

    checkTag("成功", s.toneSuccess, true);
    checkTag("待处理", s.toneWarning, true);
    checkTag("失败", s.toneError, true);
    checkTag("进行中", s.toneProcessing, true);
    checkTag("自定义", s.toneNeutral, false);

    // 核对 display.module.css 与令牌的 WCAG AA 对比度
    const css = readFileSync(resolve(process.cwd(), "src/foundation/display/display.module.css"), "utf8");
    expect(css).toContain("border-radius: var(--hi-radius-full)");
    expect(css).toContain("font-weight: 600");

    const pairs: [string, string, string][] = [
      ["success", tokens["color-success"], tokens["color-success-bg"]],
      ["warning", tokens["color-warning"], tokens["color-warning-bg"]],
      ["error", tokens["color-error"], tokens["color-error-bg"]],
      ["processing", tokens["color-info"], tokens["color-info-bg"]],
      ["neutral", tokens["color-text-secondary"], tokens["color-fill-2"]],
    ];
    for (const [name, fg, bg] of pairs) {
      expect(contrastRatio(fg, bg), `${name} contrast`).toBeGreaterThanOrEqual(4.5);
    }
  });
});
