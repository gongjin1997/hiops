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

  it("开关类表单项不显示“（可选）”标注", () => {
    // 必填/可选标记由全局 formRequiredMark 统一画（DESIGN.md 5.7），开关项靠样式隐藏“（可选）”。
    const overrides = readFileSync(resolve(process.cwd(), "src/design/overrides.css"), "utf8");
    expect(overrides).toContain(".ant-form-item:has(.ant-switch) .hi-form-optional");
    const forms = readFileSync(resolve(process.cwd(), "src/components/Overlay/Forms.tsx"), "utf8");
    expect(forms).toContain('className="hi-form-optional"');
    const app = readFileSync(resolve(process.cwd(), "src/app/App.tsx"), "utf8");
    expect(app).toContain("requiredMark: formRequiredMark");
  });
});
