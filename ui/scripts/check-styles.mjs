// 样式检查（DESIGN.md 4.8、9.9）：
// 1. 组件库内部类名（.ant-*）只允许出现在 src/design/overrides.css；
// 2. 十六进制颜色只允许出现在 src/design/（令牌的唯一来源）；
// 3. 业务样式（src/features/**/*.css）不写像素值，用 var(--hi-space-*) 等令牌；1px、2px 的边线除外。
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative, sep } from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../src", import.meta.url));
const files = [];
const walk = (dir) => {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) walk(p);
    else if (p.endsWith(".css")) files.push(p);
  }
};
walk(root);

const problems = [];
for (const file of files) {
  const rel = relative(root, file).split(sep).join("/");
  const text = readFileSync(file, "utf8").replace(/\/\*[\s\S]*?\*\//g, (c) => c.replace(/[^\n]/g, " "));
  const lines = text.split("\n");
  lines.forEach((line, i) => {
    const at = `src/${rel}:${i + 1}`;
    if (/\.ant-[a-z]/.test(line) && rel !== "design/overrides.css") problems.push(`${at} 不要用 .ant-* 选择器`);
    if (/#[0-9a-fA-F]{3,8}\b/.test(line) && !rel.startsWith("design/")) problems.push(`${at} 颜色用 var(--hi-*)，不写十六进制`);
    if (rel.startsWith("features/")) {
      for (const m of line.matchAll(/(?<![\w-])(\d+(?:\.\d+)?)px\b/g)) {
        if (m[1] !== "1" && m[1] !== "2") problems.push(`${at} 业务样式不写像素值（${m[0]}），用令牌`);
      }
    }
  });
}

if (problems.length) {
  console.error(problems.join("\n"));
  console.error(`样式检查未通过：${problems.length} 处`);
  process.exit(1);
}
console.log(`样式检查通过：${files.length} 个样式文件`);
