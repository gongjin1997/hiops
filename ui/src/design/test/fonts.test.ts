// @vitest-environment node
// 内嵌字体加载与预热（DESIGN.md 4.2）：
// 1. 构建期插件只对 Inter 注入 <link rel="preload">，绝不对思源黑体写静态 preload（保留 local() 零下载）；
// 2. 启动期 preloadSiteFonts 触发 Inter 与思源黑体 Regular 的 document.fonts.load，不预拉 Bold，缺 fonts 接口时安全降级；
// 3. global.css 声明四份内嵌 woff2、font-display: swap、local() 优先顺序，且字表覆盖 ⌘（U+2318）。
import { existsSync, readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it, vi } from "vitest";
import type { HtmlTagDescriptor, IndexHtmlTransformContext, IndexHtmlTransformResult } from "vite";
import { preloadFonts } from "../../../vite.config";
import { preloadSiteFonts } from "../tokens";

describe("内嵌字体与预加载（DESIGN.md 4.2）", () => {
  it("构建插件只为 Inter 注入 preload，不为思源黑体或等宽字体注入静态 preload", () => {
    const plugin = preloadFonts();
    const hook = plugin.transformIndexHtml;
    expect(hook && typeof hook === "object" && "handler" in hook).toBe(true);
    if (!hook || typeof hook !== "object" || !("handler" in hook)) return;

    const bundle = {
      "assets/inter-latin-wght-normal-f1e245c9.woff2": {},
      "assets/jetbrains-mono-latin-wght-normal-7d088157.woff2": {},
      "assets/noto-sans-sc-regular-subset-75f0388c.woff2": {},
      "assets/noto-sans-sc-bold-subset-e412c30e.woff2": {},
      "assets/index-12345678.js": {},
    } as unknown as NonNullable<IndexHtmlTransformContext["bundle"]>;

    const result = hook.handler.call({} as never, "<html><head></head></html>", {
      path: "/index.html",
      filename: "index.html",
      bundle,
    }) as Exclude<IndexHtmlTransformResult, string | HtmlTagDescriptor[] | void>;

    expect(result.tags).toEqual([
      {
        tag: "link",
        attrs: {
          rel: "preload",
          href: "/assets/inter-latin-wght-normal-f1e245c9.woff2",
          as: "font",
          type: "font/woff2",
          crossorigin: "",
        },
        injectTo: "head",
      },
    ]);
  });

  it("preloadSiteFonts 预热 Inter 与思源黑体 Regular 且不预拉 Bold，异常与缺失环境安全忽略", async () => {
    const calls: Array<[string, string | undefined]> = [];
    const load = vi.fn((font: string, text?: string) => {
      calls.push([font, text]);
      return Promise.reject(new Error("offline test"));
    });
    const fakeDoc = { fonts: { load } } as unknown as Document;

    expect(() => preloadSiteFonts(fakeDoc)).not.toThrow();
    expect(calls).toEqual([
      ['400 14px "Inter"', "HiOPS 0123456789"],
      ['400 14px "Noto Sans SC"', "运维平台"],
    ]);
    expect(calls.some(([f]) => /600|700/.test(f))).toBe(false);

    // 缺少 document.fonts 时不报错
    expect(() => preloadSiteFonts({} as Document)).not.toThrow();
  });

  it("global.css 保留四份内嵌 woff2、local() 优先顺序与 font-display: swap，字表包含 ⌘", () => {
    const root = resolve(process.cwd(), "src/design");
    const css = readFileSync(resolve(root, "global.css"), "utf8");
    const fontFiles = [
      "inter-latin-wght-normal.woff2",
      "jetbrains-mono-latin-wght-normal.woff2",
      "noto-sans-sc-regular-subset.woff2",
      "noto-sans-sc-bold-subset.woff2",
    ];
    for (const f of fontFiles) {
      expect(existsSync(resolve(root, "fonts", f)), f).toBe(true);
      expect(css).toContain(`./fonts/${f}`);
    }
    const faces = css.match(/@font-face\s*\{[\s\S]*?\}/g) ?? [];
    expect(faces).toHaveLength(4);
    for (const face of faces) expect(face).toContain("font-display: swap");

    const notoFaces = faces.filter((f) => f.includes('font-family: "Noto Sans SC"'));
    expect(notoFaces).toHaveLength(2);
    for (const face of notoFaces) {
      const localIdx = face.indexOf("local(");
      const urlIdx = face.indexOf("url(");
      expect(localIdx).toBeGreaterThan(-1);
      expect(localIdx).toBeLessThan(urlIdx);
    }

    const subset = readFileSync(resolve(root, "fonts/noto-sans-sc-subset.txt"), "utf8");
    expect(subset).toContain("⌘");
  });
});
