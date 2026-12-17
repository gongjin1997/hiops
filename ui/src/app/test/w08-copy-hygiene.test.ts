import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative, sep } from "node:path";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";

function collectI18nFiles(dir: string): string[] {
  const out: string[] = [];
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) out.push(...collectI18nFiles(p));
    else if (p.endsWith(".ts")) out.push(p);
  }
  return out;
}

describe("W08 界面文案洁净度与表单可选标注规范", () => {
  const i18nRoot = resolve(process.cwd(), "src/i18n/zh-CN");
  const files = collectI18nFiles(i18nRoot);

  it("文案字符串不含开发清单编号及“待后端”“暂未接入”字样", () => {
    const hits: string[] = [];
    for (const f of files) {
      const rel = relative(i18nRoot, f).split(sep).join("/");
      const lines = readFileSync(f, "utf8").split("\n");
      lines.forEach((line, idx) => {
        const trimmed = line.trim();
        if (trimmed.startsWith("//") || trimmed.startsWith("*")) return;
        if (/\bP[0-8]-\d+\b/.test(line) || /待后端|暂未接入/.test(line)) {
          hits.push(`${rel}:${idx + 1}: ${trimmed}`);
        }
      });
    }
    expect(hits).toEqual([]);
  });

  it("表单字段文案不重复自带“（选填）”或“（可选）”", () => {
    const hits: string[] = [];
    for (const f of files) {
      const rel = relative(i18nRoot, f).split(sep).join("/");
      if (rel === "common.ts") continue;
      const lines = readFileSync(f, "utf8").split("\n");
      lines.forEach((line, idx) => {
        const trimmed = line.trim();
        if (trimmed.startsWith("//") || trimmed.startsWith("*")) return;
        if (/选填|（可选）/.test(line)) {
          hits.push(`${rel}:${idx + 1}: ${trimmed}`);
        }
      });
    }
    expect(hits).toEqual([]);
  });

  it("表单只给必填项加组件库默认的星号，不另画“（可选）”", () => {
    // 必填标记统一用组件库表单的默认样式（DESIGN.md 5.4），全局不再自定义 requiredMark，也不靠 :has() 隐藏标注。
    const overrides = readFileSync(resolve(process.cwd(), "src/design/overrides.css"), "utf8");
    expect(overrides).not.toContain(":has(");
    const app = readFileSync(resolve(process.cwd(), "src/app/App.tsx"), "utf8");
    expect(app).not.toContain("requiredMark");
  });
});
