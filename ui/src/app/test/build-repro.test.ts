import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";

describe("W11 前端构建可复现", () => {
  it("vite.config.ts 不向产物注入 wall-clock 构建时间", () => {
    const src = readFileSync(resolve(process.cwd(), "vite.config.ts"), "utf8");
    expect(src).not.toContain("new Date()");
    expect(src).not.toContain("__HIOPS_BUILD_TIME__");
    expect(src).not.toContain("__HIOPS_VERSION__");
  });
});
