import js from '@eslint/js'
import reactHooks from 'eslint-plugin-react-hooks'
import reactRefresh from 'eslint-plugin-react-refresh'
import globals from 'globals'
import tseslint from 'typescript-eslint'
import hiops from './eslint/hiops-plugin.js'

export default tseslint.config(
  {
    ignores: [
      'dist',
      'dist-*',
      'coverage',
      'playwright-report',
      'test-results',
      'src/api/schema.d.ts',
    ],
  },
  {
    extends: [js.configs.recommended, ...tseslint.configs.recommended],
    files: ['**/*.{ts,tsx}'],
    languageOptions: {
      ecmaVersion: 2022,
      globals: globals.browser,
    },
    plugins: {
      'react-hooks': reactHooks,
      'react-refresh': reactRefresh,
      hiops,
    },
    rules: {
      ...reactHooks.configs.recommended.rules,
      // React Compiler 的建议规则不强制：本工程不启用编译器
      'react-hooks/set-state-in-effect': 'off',
      'react-hooks/refs': 'off',
      'react-hooks/purity': 'off',
      'react-hooks/immutability': 'off',
      'react-hooks/incompatible-library': 'off',
      'react-hooks/preserve-manual-memoization': 'off',
      '@typescript-eslint/no-unused-vars': [
        'error',
        { argsIgnorePattern: '^_', varsIgnorePattern: '^_' },
      ],
      '@typescript-eslint/consistent-type-imports': 'error',
      // 校验规则里要拦控制字符，正则里写它们是有意的
      'no-control-regex': 'off',
      'no-console': ['error', { allow: ['error'] }],
      'hiops/no-cjk-literal': 'error',
      'hiops/no-raw-style': 'error',
      'hiops/no-direct-fetch': 'error',
      'hiops/no-cross-module-import': 'error',
      'hiops/no-raw-control': 'error',
      // Chrome 88 没有、也没有补齐的接口。AbortSignal.timeout / any、crypto.randomUUID、Object.hasOwn 已在 src/lib/compat/polyfills.ts 补齐
      'no-restricted-globals': [
        'error',
        { name: 'structuredClone', message: 'Chrome 98 才支持，请用 @/lib/utils 的 deepClone()' },
      ],
    },
  },
  {
    // 热更新边界只管页面文件；底座和分组的公共件常把组件和它的小工具写在一起
    files: ['src/modules/*/pages/*.tsx'],
    rules: { 'react-refresh/only-export-components': ['warn', { allowConstantExport: true }] },
  },
  {
    files: ['src/**/*.test.{ts,tsx}', 'src/**/test/**', 'src/testing/**'],
    rules: { 'no-restricted-globals': 'off' },
  },
  {
    files: ['scripts/**/*.mjs', '*.config.{js,ts}'],
    languageOptions: { globals: globals.node },
  },
)
