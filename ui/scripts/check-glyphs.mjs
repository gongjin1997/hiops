// 缺字检查：界面上用到的每个非 ASCII 字符（汉字、标点、符号）都要在思源黑体子集的字表里，不然会用系统字体顶上，粗细和高低都不一样。
// 缺字时列出缺的字；补字的办法是重新生成子集：npm run fonts:subset（需要 fontTools，见 scripts/subset-fonts.py）。
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";

const src = fileURLToPath(new URL("../src", import.meta.url));
const charset = new Set(readFileSync(join(src, "design/fonts/noto-sans-sc-subset.txt"), "utf8").replace(/\n/g, ""));
// ASCII 由 Inter 和系统字体显示，其余字符都要在子集里。
const needsGlyph = (ch) => ch.codePointAt(0) > 0x7f;

const files = [];
const walk = (dir) => {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) {
      if (name !== "test") walk(p);
    } else if (/\.tsx?$/.test(name)) files.push(p);
  }
};
walk(src);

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
console.log(`缺字检查通过：${files.length} 个文件，字表 ${charset.size} 个字`);
