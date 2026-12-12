// @vitest-environment node
// 令牌与设计稿一致（DESIGN.md 附录 B：tokens.css 是令牌的书面来源）。
import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { tokens, tokensCssText } from "../tokens";

const css = readFileSync(fileURLToPath(new URL("../../../../docs/design/mockups/tokens.css", import.meta.url)), "utf8");
const root = css.slice(css.indexOf(":root {"));
const mock = Object.fromEntries([...root.matchAll(/--hi-([a-z0-9-]+):\s*([^;]+);/g)].map((m) => [m[1], m[2].trim()]));

describe("设计令牌", () => {
  it("与设计稿 tokens.css 的变量一一对应、取值相同", () => {
    expect(Object.keys(tokens).sort()).toEqual(Object.keys(mock).sort());
    for (const [k, v] of Object.entries(tokens)) expect(v, k).toBe(mock[k]);
  });
  it("生成 :root 上的 --hi-* 变量", () => {
    expect(tokensCssText()).toContain("--hi-color-primary:#1f1e1c");
    expect(tokensCssText().startsWith(":root{")).toBe(true);
  });
});
