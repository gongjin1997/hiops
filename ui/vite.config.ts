/// <reference types="vitest/config" />
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { brotliCompressSync, constants, gzipSync } from "node:zlib";
import { fileURLToPath } from "node:url";
import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin } from "vite";

// 构建时为 Inter 注入 <link rel="preload">（DESIGN.md 4.2）：
// 思源黑体 Regular 在 global.css 里先匹配 local()，不能写静态 preload 以免本机已装时重复下载；
// 中文字体由启动期的 preloadSiteFonts() 通过 document.fonts.load 触发，命中 local() 时零下载。
export function preloadFonts(): Plugin {
  let base = "/";
  return {
    name: "hiops-preload-fonts",
    apply: "build",
    configResolved(config) {
      base = config.base.endsWith("/") ? config.base : `${config.base}/`;
    },
    transformIndexHtml: {
      order: "post",
      handler(html, ctx) {
        if (!ctx.bundle) return html;
        const inter = Object.keys(ctx.bundle)
          .filter((file) => /(?:^|\/)inter-latin-wght-normal-[^/]+\.woff2$/.test(file))
          .sort();
        if (!inter.length) return html;
        return {
          html,
          tags: inter.map((file) => ({
            tag: "link",
            attrs: {
              rel: "preload",
              href: `${base}${file.replace(/^\/+/, "")}`,
              as: "font",
              type: "font/woff2",
              crossorigin: "",
            },
            injectTo: "head",
          })),
        };
      },
    },
  };
}

// 构建时生成预压缩文件（DESIGN.md 9.8）：服务端按 Accept-Encoding 返回 .br 或 .gz。
// 在文件写盘之后压缩（writeBundle），保证压缩的是最终内容（分块间的引用在 generateBundle 之后还会被改写）。
// woff2 本身已经压缩，不再处理；小于 1 KiB 的文件压缩不划算，也跳过。
function precompress(): Plugin {
  const compressible = /\.(js|css|svg|html|json|txt)$/;
  return {
    name: "hiops-precompress",
    apply: "build",
    writeBundle(options, bundle) {
      const dir = options.dir ?? "dist";
      for (const fileName of Object.keys(bundle)) {
        if (!compressible.test(fileName)) continue;
        const file = join(dir, fileName);
        const buf = readFileSync(file);
        if (buf.length < 1024) continue;
        writeFileSync(`${file}.gz`, gzipSync(buf, { level: 9 }));
        writeFileSync(`${file}.br`, brotliCompressSync(buf, { params: { [constants.BROTLI_PARAM_QUALITY]: 11 } }));
      }
    },
  };
}

const backend = process.env.HIOPS_DEV_BACKEND ?? "http://127.0.0.1:18090";

// 浏览器基线（DESIGN.md 1.3）：Chrome、Edge 92 及以上为主，Firefox 尝试支持（按同期的 90 降级语法）。
// 语法和 CSS 由构建降级；运行时接口由 src/lib/compat/polyfills.ts 补齐，scripts/check-compat.mjs 拦截清单外的新接口。
export const browserTargets = ["chrome92", "edge92", "firefox90"];

export default defineConfig({
  base: "/",
  plugins: [react(), preloadFonts(), precompress()],
  resolve: {
    alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) },
  },
  server: {
    port: 5173,
    fs: {
      // 允许离线帮助页直接读取仓库根目录 docs/用户手册.md（单一正文来源）
      allow: [
        fileURLToPath(new URL(".", import.meta.url)),
        fileURLToPath(new URL("../docs", import.meta.url)),
      ],
    },
    proxy: {
      "/api": { target: backend, changeOrigin: false },
    },
  },
  build: {
    assetsDir: "assets",
    target: browserTargets,
    cssTarget: browserTargets,
    sourcemap: false,
    chunkSizeWarningLimit: 1200,
    rolldownOptions: {
      output: {
        hashCharacters: "hex",
        codeSplitting: {
          groups: [
            { name: "react", test: /node_modules[\\/](react|react-dom|react-router|scheduler)[\\/]/, priority: 30 },
            { name: "antd", test: /node_modules[\\/](antd|@ant-design|rc-[^\\/]+|@rc-component|dayjs)[\\/]/, priority: 20 },
            { name: "codemirror", test: /node_modules[\\/](@codemirror|@lezer|crelt|style-mod|w3c-keyname)[\\/]/, priority: 20 },
            { name: "echarts", test: /node_modules[\\/](echarts|zrender)[\\/]/, priority: 20 },
          ],
        },
      },
    },
  },
  test: {
    environment: "jsdom",
    setupFiles: ["./src/testing/setup.ts"],
    css: false,
    include: ["src/**/*.test.{ts,tsx}"],
    // 全量并行跑时，表单和抽屉多的用例在慢机器上会超过默认的 5 秒（单跑 1–3 秒）；放宽到 30 秒，只防卡死，不掩盖失败
    testTimeout: 30_000,
    hookTimeout: 30_000,
  },
});
