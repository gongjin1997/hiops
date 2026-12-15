// 原点阵保留自 a2f8942f，字形、间距和空格均沿用原稿。
/** 5 × 7 点阵字（只收标牌用到的字母）。 */
const GLYPHS: Record<string, readonly string[]> = {
  H: ["#...#", "#...#", "#...#", "#####", "#...#", "#...#", "#...#"],
  A: [".###.", "#...#", "#...#", "#####", "#...#", "#...#", "#...#"],
  N: ["#...#", "##..#", "#.#.#", "#..##", "#...#", "#...#", "#...#"],
  D: ["####.", "#...#", "#...#", "#...#", "#...#", "#...#", "####."],
  I: [".###.", "..#..", "..#..", "..#..", "..#..", "..#..", ".###."],
  F: ["#####", "#....", "#....", "####.", "#....", "#....", "#...."],
  R: ["####.", "#...#", "#...#", "####.", "#.#..", "#..#.", "#...#"],
};

/** 把一行字排成点阵：返回列数和每个点（col 从左往右，row 从上往下，on 表示亮）。字间空一列，空格占三列。 */
export function dotText(text: string): { cols: number; dots: { col: number; row: number; on: boolean }[] } {
  const dots: { col: number; row: number; on: boolean }[] = [];
  let col = 0;
  for (const ch of text) {
    const g = GLYPHS[ch];
    if (!g) {
      col += 3;
      continue;
    }
    for (let r = 0; r < 7; r++) for (let c = 0; c < 5; c++) dots.push({ col: col + c, row: r, on: g[r][c] === "#" });
    col += 6;
  }
  return { cols: col - 1, dots };
}
