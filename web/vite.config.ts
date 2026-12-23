/// <reference types="vitest/config" />
import { readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { brotliCompressSync, constants, gzipSync } from 'node:zlib'
import legacy from '@vitejs/plugin-legacy'
import react from '@vitejs/plugin-react'
import { defineConfig, type Plugin } from 'vite'

/**
 * 兼容目标：Chrome 88 内核（国产浏览器、内网终端）。语法由 esbuild 降级，运行时接口由 plugin-legacy 按实际用到的注入，
 * 样式锁定 Tailwind v3。改这里时同步改 package.json 的 browserslist。
 */
const modernTargets = ['chrome>=87', 'edge>=88', 'firefox>=78', 'safari>=14']

/**
 * 构建时生成预压缩文件，服务端按 Accept-Encoding 返回 .br 或 .gz。写盘之后再压，保证压的是最终内容。
 * 小于 1 KiB 的不划算；woff2 本身已经压缩。
 */
function precompress(): Plugin {
  return {
    name: 'hiops-precompress',
    apply: 'build',
    enforce: 'post',
    writeBundle(options, bundle) {
      const dir = options.dir ?? 'dist'
      for (const name of Object.keys(bundle)) {
        if (!/\.(js|css|svg|html|json|txt)$/.test(name)) continue
        const file = join(dir, name)
        const buf = readFileSync(file)
        if (buf.length < 1024) continue
        writeFileSync(`${file}.gz`, gzipSync(buf, { level: 9 }))
        writeFileSync(
          `${file}.br`,
          brotliCompressSync(buf, { params: { [constants.BROTLI_PARAM_QUALITY]: 11 } }),
        )
      }
    },
  }
}

const backend = process.env.HIOPS_DEV_BACKEND ?? 'http://127.0.0.1:18090'

export default defineConfig({
  base: '/',
  plugins: [
    react(),
    legacy({ renderLegacyChunks: false, modernPolyfills: true, modernTargets }),
    precompress(),
  ],
  resolve: { alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) } },
  server: {
    port: 5174,
    // 帮助页直接读仓库里的 docs/用户手册.md，正文只有一份
    fs: {
      allow: [
        fileURLToPath(new URL('.', import.meta.url)),
        fileURLToPath(new URL('../docs', import.meta.url)),
      ],
    },
    proxy: { '/api': { target: backend, changeOrigin: false } },
  },
  build: {
    assetsDir: 'assets',
    cssTarget: 'chrome87',
    sourcemap: false,
    chunkSizeWarningLimit: 1200,
    rollupOptions: {
      output: {
        hashCharacters: 'hex',
        // 大的第三方库各自成块：升级业务代码时浏览器不用重新下载它们；图表和编辑器只在用到的页面加载
        manualChunks(id) {
          if (/[\\/]src[\\/]i18n[\\/]/.test(id)) return 'i18n'
          if (!id.includes('node_modules')) return
          if (/[\\/](react|react-dom|react-router|scheduler)[\\/]/.test(id)) return 'react'
          if (
            /[\\/](@radix-ui|@floating-ui|@rc-component|sonner|lucide-react|react-day-picker)[\\/]/.test(
              id,
            )
          )
            return 'ui'
          if (/[\\/](@codemirror|@lezer|crelt|style-mod|w3c-keyname)[\\/]/.test(id))
            return 'codemirror'
          if (/[\\/](echarts|zrender)[\\/]/.test(id)) return 'echarts'
        },
      },
    },
  },
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./src/testing/setup.ts'],
    css: false,
    include: ['src/**/*.test.{ts,tsx}'],
    // 全量并行跑时，表单和抽屉多的用例在慢机器上会超过默认的 5 秒；放宽只防卡死，不掩盖失败
    testTimeout: 30_000,
    hookTimeout: 30_000,
  },
})
