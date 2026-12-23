import js from '@eslint/js'
import reactHooks from 'eslint-plugin-react-hooks'
import reactRefresh from 'eslint-plugin-react-refresh'
import globals from 'globals'
import tseslint from 'typescript-eslint'

export default tseslint.config(
  { ignores: ['dist', 'dist-*', 'coverage', 'playwright-report', 'test-results', 'examples'] },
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
    },
    rules: {
      ...reactHooks.configs.recommended.rules,
      'react-refresh/only-export-components': ['warn', { allowConstantExport: true }],
      '@typescript-eslint/no-unused-vars': ['error', { argsIgnorePattern: '^_', varsIgnorePattern: '^_' }],
      '@typescript-eslint/consistent-type-imports': 'error',
      // Chrome 88 不支持这些 API，也不在 core-js 垫片里，统一禁止
      'no-restricted-properties': [
        'error',
        { object: 'crypto', property: 'randomUUID', message: 'Chrome 92 才支持，请用 @/lib/utils 的 uid()' },
        { object: 'AbortSignal', property: 'timeout', message: 'Chrome 103 才支持，请用 setTimeout + AbortController' },
      ],
      'no-restricted-globals': [
        'error',
        { name: 'structuredClone', message: 'Chrome 98 才支持，请用 @/lib/utils 的 deepClone()' },
      ],
    },
  },
  {
    files: ['src/components/ui/**/*.tsx', 'src/app/**/*.tsx', 'src/test/**/*.tsx', 'src/components/common/confirm.tsx', 'src/components/common/icon.tsx'],
    rules: { 'react-refresh/only-export-components': 'off' },
  },
  {
    files: ['scripts/**/*.mjs', '*.config.{js,ts}'],
    languageOptions: { globals: globals.node },
  },
)
