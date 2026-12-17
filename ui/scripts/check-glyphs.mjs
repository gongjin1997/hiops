// 缺字检查（DESIGN.md 4.2）：界面文案用到的每个非 ASCII 字符（汉字、标点、符号）都要在思源黑体子集的字表里。
// 文案来源：src/i18n、src/lib/status 的 .ts/.tsx，以及各分组的 messages.json（DESIGN.md 9.6）。
// 缺字时列出缺的字；补字的办法是重新生成子集：npm run fonts:subset（需要 fontTools，见 scripts/subset-fonts.py）。
// 字表只列子集字体里真有字形的字符，所以字体本身没有的符号（例如 ✗）也会在这里报出来，要换一个字符。
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";

const src = fileURLToPath(new URL("../src", import.meta.url));
const charset = new Set(readFileSync(join(src, "design/fonts/noto-sans-sc-subset.txt"), "utf8").replace(/\n/g, ""));
// ASCII 由 Inter 和系统字体显示，其余字符都要在子集里。
const needsGlyph = (ch) => ch.codePointAt(0) > 0x7f;

const files = [];
const walk = (dir, accept) => {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) {
      if (name !== "test" && name !== "node_modules") walk(p, accept);
    } else if (accept(name)) files.push(p);
  }
};
const isMessageCode = (name) => /\.(ts|tsx)$/.test(name) && !/\.test\.tsx?$/.test(name);
for (const dir of ["i18n", "lib/status"]) {
  try { walk(join(src, dir), isMessageCode); } catch { /* 目录不存在时跳过 */ }
}
walk(src, (name) => name === "messages.json");

const missing = new Map();
for (const file of files) {
  for (const ch of readFileSync(file, "utf8")) {
    if (needsGlyph(ch) && !charset.has(ch)) {
      if (!missing.has(ch)) missing.set(ch, relative(src, file));
    }
  }
}
if (missing.size) {
  console.error(`字体子集缺 ${missing.size} 个字：${[...missing.keys()].join("")}`);
  for (const [ch, file] of missing) console.error(`  ${ch}  首次出现在 src/${file}`);
  console.error("请运行 npm run fonts:subset 重新生成子集（见 scripts/subset-fonts.py）。");
  process.exit(1);
}
console.log(`缺字检查通过：${files.length} 个文案文件，字表 ${charset.size} 个字`);
