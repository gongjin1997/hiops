// 缺字检查（DESIGN.md 4.2）：界面文案（src/i18n）用到的每个汉字和中文标点都要在思源黑体子集的字表里。
// 缺字时列出缺的字；补字的办法是重新生成子集：npm run fonts:subset（需要 fontTools，见 scripts/subset-fonts.py）。
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";

const src = fileURLToPath(new URL("../src", import.meta.url));
const charset = new Set(readFileSync(join(src, "design/fonts/noto-sans-sc-subset.txt"), "utf8").replace(/\n/g, ""));
const isCjk = (ch) => {
  const o = ch.codePointAt(0);
  return (o >= 0x3000 && o <= 0x303f) || (o >= 0x3400 && o <= 0x4dbf) || (o >= 0x4e00 && o <= 0x9fff) ||
    (o >= 0xf900 && o <= 0xfaff) || (o >= 0xff00 && o <= 0xffef);
};

const files = [];
const walk = (dir) => {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) walk(p);
    else if (/\.(ts|tsx)$/.test(p) && !/\.test\.tsx?$/.test(p)) files.push(p);
  }
};
for (const dir of ["i18n", "lib/status"]) {
  try { walk(join(src, dir)); } catch { /* 目录不存在时跳过 */ }
}

const missing = new Map();
for (const file of files) {
  for (const ch of readFileSync(file, "utf8")) {
    if (isCjk(ch) && !charset.has(ch)) {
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
