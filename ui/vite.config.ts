/// <reference types="vitest/config" />
import { readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath, URL } from 'node:url'
import { gzipSync } from 'node:zlib'
import legacy from '@vitejs/plugin-legacy'
import react from '@vitejs/plugin-react'
import { defineConfig, type Plugin } from 'vite'

/**
 * 浏览器基线是 Chrome、Edge 92，构建按更低的 87 降级（common-web 的目标），留出余量。
 * 语法由 esbuild 降级，缺的接口由 plugin-legacy 按实际用到的补 core-js。
 * 样式锁定 Tailwind 3，不用 oklch、color-mix。改这里时同步改 package.json 的 browserslist。
 */
const modernTargets = ['chrome>=87', 'edge>=88', 'firefox>=78', 'safari>=14']

/**
 * 构建时生成预压缩的 .gz，internal/web/site.go 直接发出去。HTTP 下浏览器不认 br，所以只做这一种。
 * 写盘以后再压，保证压的是最终内容。woff2 本身压过，小于 1 KiB 的不划算，都跳过。
 */
function precompress(): Plugin {
  return {
    name: 'hiops-precompress',
    apply: 'build',
    enforce: 'post',
    writeBundle(options, bundle) {
      for (const name of Object.keys(bundle)) {
        if (!/\.(js|css|svg|html|json|txt)$/.test(name)) continue
        const file = join(options.dir!, name)
        const body = readFileSync(file)
        if (body.length >= 1024) writeFileSync(`${file}.gz`, gzipSync(body, { level: 9 }))
      }
    },
  }
}

export default defineConfig({
  plugins: [
    react(),
    legacy({ renderLegacyChunks: false, modernPolyfills: true, modernTargets }),
    precompress(),
  ],
  resolve: {
    alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) },
  },
  server: {
    port: 5173,
    proxy: { '/api': process.env.HIOPS_DEV_BACKEND ?? 'http://127.0.0.1:8080' },
  },
  build: {
    // 页面编进 Go 程序里，构建结果跟着代码一起提交
    outDir: '../internal/web/dist',
    emptyOutDir: true,
    cssTarget: 'chrome87',
    chunkSizeWarningLimit: 900,
    // 十六进制的文件名：默认的写法里会碰巧出现像英文词的一段，通不过禁用词检查
    rollupOptions: { output: { hashCharacters: 'hex' } },
  },
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./src/test/setup.ts'],
    include: ['src/**/*.test.{ts,tsx}'],
    css: false,
    // 全量并行时，表单多的用例在慢机器上会超过默认的 5 秒；只防卡死
    testTimeout: 30_000,
    hookTimeout: 30_000,
  },
})
