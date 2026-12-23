#!/usr/bin/env python3
"""生成思源黑体（Noto Sans SC）常用字子集。

字表 = GB2312 一级字（3,755 个）+ 界面代码里用到的全部非 ASCII 字符（和 scripts/check-glyphs.mjs 查的范围相同）+ 中文标点。
输出两个字重的 woff2 和字表文件 noto-sans-sc-subset.txt；三者都提交进仓库，构建时不重新生成，
所以离线构建不需要字体工具。字表只写两个字重的子集里都有字形的字符，源字体没有的字符会打印出来、不进字表，
这样 scripts/check-glyphs.mjs 在 CI 里能查出界面文案里字体显示不了的字。

用法（需要 fontTools 和 brotli，建议放在独立的虚拟环境里）：
  python3 -m venv /tmp/fontenv && /tmp/fontenv/bin/pip install fonttools brotli
  /tmp/fontenv/bin/python scripts/subset-fonts.py [--regular 路径 --bold 路径 --index 2]

默认读取本机安装的 Noto Sans CJK（fonts-noto-cjk 包），TTC 里第 2 个字体是简体中文（SC）。
子集只做裁剪，不改字形，许可证 SIL OFL 1.1 见 src/design/fonts/LICENSE-NotoSansSC.txt。
"""
import argparse
import pathlib
import re
import sys

from fontTools import subset
from fontTools.ttLib import TTCollection

UI = pathlib.Path(__file__).resolve().parent.parent
FONTS = UI / "src" / "design" / "fonts"

# 中文标点与常用符号：全角标点、引号、破折号、省略号、间隔号、方括号、单位与箭头
PUNCT = "，。、；：？！“”‘’（）《》〈〉【】『』「」—…·～￥％＋－×÷＝＜＞°℃‰№→←↑↓▲▼●○◆◇■□△▽★☆✓✗　"


def gb2312_level1() -> set[str]:
    chars = set()
    for hi in range(0xB0, 0xD8):
        for lo in range(0xA1, 0xFF):
            if hi == 0xD7 and lo > 0xF9:  # D7FA–D7FE 没有分配
                continue
            chars.add(bytes([hi, lo]).decode("gb2312"))
    assert len(chars) == 3755, len(chars)
    return chars


def ui_text_chars() -> set[str]:
    chars: set[str] = set()
    for path in (UI / "src").rglob("*.ts*"):
        if path.suffix in (".ts", ".tsx") and "test" not in path.relative_to(UI).parts:
            chars.update(ch for ch in path.read_text(encoding="utf-8") if ord(ch) > 0x7F)
    return chars


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--regular", default="/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc")
    ap.add_argument("--bold", default="/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc")
    ap.add_argument("--index", type=int, default=2, help="TTC 里简体中文字体的序号")
    args = ap.parse_args()

    level1 = gb2312_level1()
    extra = ui_text_chars()
    charset = level1 | extra | set(PUNCT)
    FONTS.mkdir(parents=True, exist_ok=True)
    text = "".join(sorted(charset))
    covered = set(charset)

    for weight, src in (("regular", args.regular), ("bold", args.bold)):
        coll = TTCollection(src)
        font = coll.fonts[args.index]
        family = font["name"].getDebugName(1)
        if "SC" not in family:
            print(f"{src} 第 {args.index} 个字体是 {family}，不是简体中文", file=sys.stderr)
            return 1
        opts = subset.Options()
        opts.flavor = "woff2"
        opts.notdef_outline = True
        opts.hinting = False
        opts.desubroutinize = True  # 展开子程序后 brotli 压得更小（实测 woff2 小 4%）
        sub = subset.Subsetter(options=opts)
        sub.populate(text=text)
        sub.subset(font)
        cmap = font.getBestCmap()
        covered &= {ch for ch in charset if ord(ch) in cmap}
        out = FONTS / f"noto-sans-sc-{weight}-subset.woff2"
        font.flavor = "woff2"
        font.save(out)
        print(f"{out.relative_to(UI)}: {out.stat().st_size / 1024:.0f} KiB")

    (FONTS / "noto-sans-sc-subset.txt").write_text("".join(sorted(covered)) + "\n", encoding="utf-8")
    absent = "".join(sorted(charset - covered))
    if absent:
        print(f"源字体没有这些字符，不写进字表：{absent}")

    beyond = sorted(ch for ch in extra if ch not in level1 and re.match(r"[㐀-鿿]", ch))
    print(f"字表 {len(covered)} 个字符：一级字 {len(level1)}，文案用字中不在一级字里的 {len(beyond)} 个：{''.join(beyond)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
