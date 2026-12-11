import react from "eslint-plugin-react";
import globals from "globals";

// DESIGN.md 9.9 自定义架构护栏规则：禁硬编码色值、禁绕过统一请求层直调 fetch、禁跨 feature 互相引用、禁 .ant- 样式覆盖。
const hiopsPlugin = {
  rules: {
    "no-hex-color": {
      meta: { type: "problem" },
      create(context) {
        const filename = context.filename || "";
        if (filename.includes("/src/design/")) return {};
        const hexRe = /#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})\b/;
        return {
          Literal(node) {
            if (typeof node.value === "string" && hexRe.test(node.value)) {
              context.report({ node, message: "禁止在业务与组件代码中硬编码十六进制色值，请使用设计令牌 var(--hi-*)（DESIGN.md 4.1）。" });
            }
          },
        };
      },
    },
    "no-direct-fetch": {
      meta: { type: "problem" },
      create(context) {
        const filename = context.filename || "";
        if (filename.includes("/src/lib/request/")) return {};
        return {
          CallExpression(node) {
            if (node.callee?.type === "Identifier" && node.callee.name === "fetch") {
              context.report({ node, message: "禁止直接调用 fetch，请使用 src/lib/request/client.js（DESIGN.md 9.4）。" });
            }
          },
        };
      },
    },
    "no-cross-feature-import": {
      meta: { type: "problem" },
      create(context) {
        const filename = (context.filename || "").replace(/\\/g, "/");
        const m = filename.match(/\/src\/features\/([^/]+)\//);
        if (!m) return {};
        const currentFeature = m[1];
        return {
          ImportDeclaration(node) {
            const src = node.source?.value || "";
            const target = src.match(/features\/([^/]+)/) || src.match(/^\.\.\/([^/]+)\//);
            if (target && src.includes("features/") && target[1] !== currentFeature) {
              context.report({ node, message: `禁止跨业务模块引用（${currentFeature} -> ${target[1]}），共享能力请下沉至 components/ 或 lib/（DESIGN.md 9.9）。` });
            }
          },
        };
      },
    },
    "no-ant-class": {
      meta: { type: "problem" },
      create(context) {
        return {
          Literal(node) {
            if (typeof node.value === "string" && /\bant-/.test(node.value)) {
              context.report({ node, message: "禁止使用 .ant-* 样式类名覆盖（DESIGN.md 4.8 & 9.9）。" });
            }
          },
        };
      },
    },
  },
};

export default [
  { ignores: ["node_modules/**", "dist/**"] },
  {
    files: ["src/**/*.{js,jsx}"],
    languageOptions: {
      ecmaVersion: "latest",
      sourceType: "module",
      globals: globals.browser,
      parserOptions: { ecmaFeatures: { jsx: true } },
    },
    plugins: { react, hiops: hiopsPlugin },
    rules: {
      "no-undef": "error",
      "no-unreachable": "error",
      "no-redeclare": "error",
      "no-dupe-keys": "error",
      "no-duplicate-case": "error",
      "no-unused-vars": [
        "error",
        { args: "after-used", argsIgnorePattern: "^_" },
      ],
      "react/jsx-uses-react": "error",
      "react/jsx-uses-vars": "error",
      "react/jsx-key": "error",
    },
  },
  {
    files: ["src/{app,components,features,lib}/**/*.{js,jsx}"],
    plugins: { hiops: hiopsPlugin },
    rules: {
      "hiops/no-hex-color": "error",
      "hiops/no-direct-fetch": "error",
      "hiops/no-cross-feature-import": "error",
      "hiops/no-ant-class": "error",
    },
  },
];
