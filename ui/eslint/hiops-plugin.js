// 运维平台前端的自定义 lint 规则（DESIGN.md 9.9）。
// 文件路径按 POSIX 斜杠判断；规则只看 src/ 下的源码。
const CJK = /[　-〿㐀-䶿一-鿿豈-﫿＀-￯]/;
const HEX = /(^|[^\w&])#(?:[0-9a-fA-F]{3,4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})\b/;

const norm = (file) => file.replaceAll("\\", "/");
const inDir = (file, dir) => norm(file).includes(`/src/${dir}/`);
const isTest = (file) => /\.test\.(ts|tsx)$/.test(file) || inDir(file, "test") || inDir(file, "testing");

/** 组件里不写中文字面量：文案放在 src/i18n 的消息目录里（9.6）。 */
const noCjkLiteral = {
  meta: { type: "problem", messages: { cjk: "界面文案放进 src/i18n 的消息目录，组件里不写中文字面量。" }, schema: [] },
  create(context) {
    const file = context.filename;
    if (inDir(file, "i18n") || isTest(file)) return {};
    const check = (node, text) => {
      if (typeof text === "string" && CJK.test(text)) context.report({ node, messageId: "cjk" });
    };
    return {
      Literal: (node) => check(node, node.value),
      TemplateElement: (node) => check(node, node.value.cooked ?? node.value.raw),
      JSXText: (node) => check(node, node.value),
    };
  },
};

/** 业务代码禁止十六进制颜色和像素字面量；组件里禁止十六进制颜色（4.1、9.9）。 */
const noRawStyle = {
  meta: {
    type: "problem",
    messages: {
      hex: "颜色用令牌（var(--hi-*) 或 tokens.ts），不写十六进制字面量。",
      px: "业务代码不写像素字面量：用封装组件的属性或令牌。",
    },
    schema: [],
  },
  create(context) {
    const file = context.filename;
    if (isTest(file) || inDir(file, "design")) return {};
    const business = inDir(file, "features");
    return {
      Literal(node) {
        if (typeof node.value === "string" && HEX.test(node.value)) context.report({ node, messageId: "hex" });
      },
      JSXAttribute(node) {
        if (!business || node.name.name !== "style" || !node.value || node.value.type !== "JSXExpressionContainer") return;
        const expr = node.value.expression;
        if (expr.type !== "ObjectExpression") return;
        for (const prop of expr.properties) {
          if (prop.type !== "Property") continue;
          const v = prop.value;
          if (v.type === "Literal" && (typeof v.value === "number" ? v.value !== 0 : /\d+px/.test(String(v.value)))) {
            context.report({ node: v, messageId: "px" });
          }
        }
      },
    };
  },
};

/** 页面不得直接调用 fetch 或 EventSource（9.4）。 */
const noDirectFetch = {
  meta: { type: "problem", messages: { fetch: "接口调用走 lib/request，不直接调用 fetch 或 EventSource。" }, schema: [] },
  create(context) {
    const file = context.filename;
    if (inDir(file, "lib/request") || isTest(file)) return {};
    return {
      CallExpression(node) {
        const c = node.callee;
        if ((c.type === "Identifier" && c.name === "fetch") ||
            (c.type === "MemberExpression" && c.property.type === "Identifier" && c.property.name === "fetch")) {
          context.report({ node, messageId: "fetch" });
        }
      },
      NewExpression(node) {
        if (node.callee.type === "Identifier" && node.callee.name === "EventSource") context.report({ node, messageId: "fetch" });
      },
    };
  },
};

/** 各分组（features/*）之间不互相引用，要共享就下沉到 components 或 lib（9.2）。 */
const noCrossFeatureImport = {
  meta: { type: "problem", messages: { cross: "分组 {{from}} 不能引用分组 {{to}}：共享的东西下沉到 components 或 lib。" }, schema: [] },
  create(context) {
    const file = norm(context.filename);
    const m = file.match(/\/src\/features\/([^/]+)\//);
    if (!m) return {};
    const from = m[1];
    const check = (node, source) => {
      if (typeof source !== "string") return;
      let to = null;
      const alias = source.match(/^@\/features\/([^/]+)/);
      if (alias) to = alias[1];
      else if (source.startsWith(".")) {
        const dir = file.slice(0, file.lastIndexOf("/"));
        const parts = (dir + "/" + source).split("/");
        const out = [];
        for (const p of parts) {
          if (p === "..") out.pop();
          else if (p !== ".") out.push(p);
        }
        const rel = out.join("/").match(/\/src\/features\/([^/]+)/);
        if (rel) to = rel[1];
      }
      if (to && to !== from) context.report({ node, messageId: "cross", data: { from, to } });
    };
    return {
      ImportDeclaration: (node) => check(node, node.source.value),
      ImportExpression: (node) => node.source.type === "Literal" && check(node, node.source.value),
      ExportNamedDeclaration: (node) => node.source && check(node, node.source.value),
      ExportAllDeclaration: (node) => check(node, node.source.value),
    };
  },
};

/** 业务代码不得用组件库的内部类名（4.8）。 */
const noAntClass = {
  meta: { type: "problem", messages: { ant: "不要依赖组件库的内部类名（ant-*），用组件属性或封装组件。" }, schema: [] },
  create(context) {
    const file = context.filename;
    if (inDir(file, "design") || isTest(file)) return {};
    const bad = /(^|[\s."'])ant-[a-z]/;
    return {
      Literal(node) {
        if (typeof node.value === "string" && bad.test(node.value)) context.report({ node, messageId: "ant" });
      },
      TemplateElement(node) {
        if (bad.test(node.value.raw)) context.report({ node, messageId: "ant" });
      },
    };
  },
};

/** 页面不写原生控件和表格：统一用组件库和底座（DESIGN.md 5）。图形里的节点、给密码管理器的隐藏字段等确需原生元素时，
 *  用 eslint-disable-next-line 并在 -- 后面写明原因。 */
const RAW = new Set(["button", "input", "select", "textarea", "table"]);
const noRawControl = {
  meta: {
    type: "problem",
    messages: { raw: "页面里不写原生 <{{name}}>：按钮用 Button、IconButton、NameLink，输入用组件库输入组件或 FileButton、FileField，表格用 DataTable。" },
    schema: [],
  },
  create(context) {
    const file = context.filename;
    if (isTest(file) || !inDir(file, "features")) return {};
    return {
      JSXOpeningElement(node) {
        if (node.name.type === "JSXIdentifier" && RAW.has(node.name.name)) context.report({ node, messageId: "raw", data: { name: node.name.name } });
      },
    };
  },
};

export default {
  meta: { name: "hiops" },
  rules: {
    "no-cjk-literal": noCjkLiteral,
    "no-raw-style": noRawStyle,
    "no-direct-fetch": noDirectFetch,
    "no-cross-feature-import": noCrossFeatureImport,
    "no-ant-class": noAntClass,
    "no-raw-control": noRawControl,
  },
};
