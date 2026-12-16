// 浏览器基线检查（DESIGN.md 1.3）：Chrome、Edge 92 及以上为主，Firefox 尝试支持。
// 构建会降级语法和部分 CSS，但运行时接口、选择器和新单位降不了级，这里按清单拦截：
// 1. 源码（src/**/*.ts、*.tsx，测试除外）：基线以上的接口，除非已在 src/lib/compat/polyfills.ts 补齐；
//    navigator.clipboard 只能在 src/lib/compat/clipboard.ts 里用；JSX 不写 inert。
// 2. 样式（src/**/*.css）：:has()、容器查询、@layer、嵌套、范围媒体查询、color-mix() 等新颜色函数、
//    lh/cq* 等新单位、dvh 等动态视口单位（桌面端写 vh）；mask 要同时写 -webkit- 前缀。
// 3. --dist <目录>：扫描构建产物里的脚本，第三方库也不能用清单外的接口和未降级的语法。
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative, sep } from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../src", import.meta.url));
const rel = (file) => relative(root, file).split(sep).join("/");

function walk(dir, accept, out = []) {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) {
      if (name !== "test" && name !== "node_modules") walk(p, accept, out);
    } else if (accept(p)) out.push(p);
  }
  return out;
}

// 去掉注释，保留换行，行号不变。字符串里的 // 不当注释（简单的状态机够用）。
function stripJsComments(text) {
  let out = "";
  let i = 0;
  let quote = "";
  while (i < text.length) {
    const c = text[i];
    const n = text[i + 1];
    if (quote) {
      out += c;
      if (c === "\\") { out += n ?? ""; i += 2; continue; }
      if (c === quote) quote = "";
      i++;
      continue;
    }
    if (c === '"' || c === "'" || c === "`") { quote = c; out += c; i++; continue; }
    if (c === "/" && n === "/") { while (i < text.length && text[i] !== "\n") i++; continue; }
    if (c === "/" && n === "*") {
      const end = text.indexOf("*/", i + 2);
      const chunk = text.slice(i, end < 0 ? text.length : end + 2);
      out += chunk.replace(/[^\n]/g, " ");
      i += chunk.length;
      continue;
    }
    out += c;
    i++;
  }
  return out;
}
const stripCssComments = (text) => text.replace(/\/\*[\s\S]*?\*\//g, (c) => c.replace(/[^\n]/g, " "));
const lineOf = (text, index) => text.slice(0, index).split("\n").length;

// 运行时接口：[正则, 说明]。已补齐的接口（Object.hasOwn、AbortSignal.any/timeout、throwIfAborted、crypto.randomUUID）不在这里。
const JS_APIS = [
  [/\.findLast(Index)?\(/, "Array.prototype.findLast（Chrome 97）"],
  [/\.(toSorted|toReversed|toSpliced)\(/, "数组的不改原数组方法（Chrome 110）"],
  [/\bstructuredClone\(/, "structuredClone（Chrome 98）"],
  [/\b(Object|Map)\.groupBy\(/, "Object.groupBy / Map.groupBy（Chrome 117）"],
  [/\bPromise\.withResolvers\(/, "Promise.withResolvers（Chrome 119）"],
  [/\bArray\.fromAsync\(/, "Array.fromAsync（Chrome 121）"],
  [/\.(union|intersection|symmetricDifference|isSubsetOf|isSupersetOf|isDisjointFrom)\(/, "Set 集合运算（Chrome 122）"],
  [/\.(isWellFormed|toWellFormed)\(/, "String.prototype.isWellFormed（Chrome 111）"],
  [/\bURL\.(canParse|parse)\(/, "URL.canParse / URL.parse（Chrome 120）"],
  [/\.startViewTransition\(/, "View Transitions（Chrome 111）"],
  [/\.(showPopover|hidePopover|togglePopover)\(|\bpopover=/, "Popover API（Chrome 114）"],
  [/\bscrollend\b|onScrollEnd/, "scrollend 事件（Chrome 114）"],
  [/\.checkVisibility\(/, "Element.checkVisibility（Chrome 105）"],
  [/\bIntl\.DurationFormat\b/, "Intl.DurationFormat（Chrome 129）"],
  [/\bIterator\.from\(|\.(drop|take)\(\d/, "迭代器辅助方法（Chrome 122）"],
];

// 样式：选择器、@ 规则和取值里的新特性。
const CSS_RULES = [
  [/:has\(/, ":has()（Chrome 105）：改用状态类名或 data-* 属性"],
  [/@container\b|\bcontainer(-type|-name)?\s*:/, "容器查询（Chrome 105）：改用 useElementWidth 写 data-* 属性"],
  [/@layer\b/, "@layer（Chrome 99）"],
  [/@scope\b|@starting-style\b/, "@scope / @starting-style（Chrome 117 以上）"],
  [/(^|[{;,]\s*)&/m, "样式嵌套（Chrome 112）"],
  [/@media[^{]*\(\s*[a-z-]+\s*[<>]=?|@media[^{]*[<>]=?\s*[a-z-]+\s*\)/, "范围媒体查询（Chrome 104）：写 max-width / min-width"],
  [/\b(color-mix|light-dark|oklch|oklab|lab|lch|hwb)\(/, "新颜色函数（Chrome 111 以上）：在 tokens.ts 里加令牌"],
  [/\d(cqi|cqw|cqh|cqb|cqmin|cqmax|lh|rlh|cap|ic)\b/, "新长度单位（Chrome 105 以上）"],
  [/\b(round|mod|rem)\(/, "CSS 取整函数（Chrome 125）"],
  [/\b(text-wrap|field-sizing|anchor-name|position-anchor|interpolate-size)\s*:/, "新属性（Chrome 114 以上）"],
  [/:(user-invalid|user-valid|popover-open)\b|:nth-(last-)?child\([^)]*\bof\b/, "新伪类（Chrome 111 以上）"],
];
const DYNAMIC_VIEWPORT = /\d(dvh|svh|lvh|dvw|svw|lvw|dvb|dvi)\b/;

function checkSource(problems) {
  const files = walk(root, (p) => /\.(ts|tsx)$/.test(p) && !/\.(test|spec)\.tsx?$/.test(p));
  for (const file of files) {
    const name = rel(file);
    if (name.startsWith("lib/compat/")) continue;
    const text = stripJsComments(readFileSync(file, "utf8"));
    const lines = text.split("\n");
    lines.forEach((line, i) => {
      const at = `src/${name}:${i + 1}`;
      for (const [rx, what] of JS_APIS) if (rx.test(line)) problems.push(`${at} ${what}：换写法，或在 src/lib/compat/polyfills.ts 里补齐`);
      if (/\bnavigator\.clipboard\b/.test(line)) problems.push(`${at} 复制用 @/lib/compat/clipboard 的 copyText（HTTP 访问时 navigator.clipboard 不存在）`);
      if (name.endsWith(".tsx") && /\sinert(\s*=|\s*\/?>|\s+[a-zA-Z{])/.test(line)) problems.push(`${at} inert（Chrome 102）：保存中锁定表单用 FormLock`);
    });
  }
  return files.length;
}

// 把样式拆成“选择器或 @ 规则 + 声明块”，声明块里逐条看属性。
function checkCss(problems) {
  const files = walk(root, (p) => p.endsWith(".css"));
  for (const file of files) {
    const name = rel(file);
    const text = stripCssComments(readFileSync(file, "utf8"));
    for (const [rx, what] of CSS_RULES) {
      const g = new RegExp(rx.source, rx.flags.includes("g") ? rx.flags : rx.flags + "g");
      for (const m of text.matchAll(g)) problems.push(`src/${name}:${lineOf(text, m.index)} ${what}`);
    }
    for (const block of text.matchAll(/\{([^{}]*)\}/g)) {
      const body = block[1];
      const decls = [...body.matchAll(/([a-z-]+)\s*:\s*([^;]+)/g)].map((m) => ({ prop: m[1], value: m[2], index: block.index + 1 + m.index }));
      decls.forEach((d) => {
        if (DYNAMIC_VIEWPORT.test(d.value)) {
          problems.push(`src/${name}:${lineOf(text, d.index)} ${d.prop} 用了动态视口单位（Chrome 108）：桌面端写 vh；压缩时 vh 兜底可能被合并掉，不要并写`);
        }
        if ((d.prop === "mask" || d.prop === "mask-image") && !decls.some((e) => e.prop === `-webkit-${d.prop}`)) {
          problems.push(`src/${name}:${lineOf(text, d.index)} ${d.prop} 要同时写 -webkit-${d.prop}（Chrome 120 才去掉前缀）`);
        }
      });
    }
  }
  return files.length;
}

// 构建产物：语法应已降级到基线；第三方库里的新接口要么补齐，要么换掉那个库。
const DIST_RULES = [
  [/\bstatic\s*\{/, "类静态块（Chrome 94）没有降级"],
  [/\bstructuredClone\(/, "structuredClone（Chrome 98）"],
  [/\.findLast(Index)?\(/, "Array.prototype.findLast（Chrome 97）"],
  [/\.(toSorted|toReversed|toSpliced)\(/, "数组的不改原数组方法（Chrome 110）"],
  [/\b(Object|Map)\.groupBy\(/, "Object.groupBy / Map.groupBy（Chrome 117）"],
  [/\bPromise\.withResolvers\(/, "Promise.withResolvers（Chrome 119）"],
  [/\bArray\.fromAsync\(/, "Array.fromAsync（Chrome 121）"],
];

function checkDist(dir, problems) {
  if (!existsSync(dir)) {
    problems.push(`构建目录不存在：${dir}`);
    return 0;
  }
  const files = walk(dir, (p) => p.endsWith(".js"));
  for (const file of files) {
    const text = readFileSync(file, "utf8");
    for (const [rx, what] of DIST_RULES) {
      const m = text.match(rx);
      if (m) {
        const from = Math.max(0, m.index - 60);
        problems.push(`${relative(dir, file)} ${what}：…${text.slice(from, m.index + 40).replace(/\s+/g, " ")}…`);
      }
    }
  }
  return files.length;
}

const problems = [];
const distAt = process.argv.indexOf("--dist");
let summary;
if (distAt >= 0) {
  const dir = process.argv[distAt + 1];
  const n = checkDist(dir, problems);
  summary = `${n} 个构建脚本`;
} else {
  const js = checkSource(problems);
  const css = checkCss(problems);
  summary = `${js} 个源码文件、${css} 个样式文件`;
}
if (problems.length) {
  console.error(problems.join("\n"));
  console.error(`浏览器基线检查未通过：${problems.length} 处（基线 Chrome 92，见 DESIGN.md 1.3）`);
  process.exit(1);
}
console.log(`浏览器基线检查通过（Chrome 92）：${summary}`);
