import globals from "globals";
import tseslint from "typescript-eslint";
import reactHooks from "eslint-plugin-react-hooks";
import hiops from "./eslint/hiops-plugin.js";

export default tseslint.config(
  { ignores: ["dist", "src/api/schema.d.ts"] },
  ...tseslint.configs.recommended,
  {
    files: ["src/**/*.{ts,tsx}"],
    languageOptions: {
      ecmaVersion: 2023,
      sourceType: "module",
      globals: { ...globals.browser },
    },
    plugins: { "react-hooks": reactHooks, hiops },
    rules: {
      ...reactHooks.configs.recommended.rules,
      // React Compiler 相关的建议规则不强制：本工程不启用编译器
      "react-hooks/set-state-in-effect": "off",
      "react-hooks/refs": "off",
      "react-hooks/purity": "off",
      "react-hooks/immutability": "off",
      "react-hooks/incompatible-library": "off",
      "react-hooks/preserve-manual-memoization": "off",
      "@typescript-eslint/no-unused-vars": ["error", { argsIgnorePattern: "^_", varsIgnorePattern: "^_" }],
      "@typescript-eslint/consistent-type-imports": "error",
      "no-console": ["error", { allow: ["error"] }],
      "hiops/no-cjk-literal": "error",
      "hiops/no-raw-style": "error",
      "hiops/no-direct-fetch": "error",
      "hiops/no-cross-feature-import": "error",
      "hiops/no-ant-class": "error",
      "hiops/no-raw-control": "error",
    },
  },
);
