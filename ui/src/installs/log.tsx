// 日志的内容：边收边解析，颜色和进度条按终端里的样子显示。
import { memo, type CSSProperties, type ReactNode } from "react";
import { createAnsiParser, type AnsiLine, type AnsiStyle } from "./ansi";

/** 写完的若干行，内容不会再变。 */
interface Block { id: number; lines: AnsiLine[]; size: number }
/** 收到现在的日志。last 是还没写完的最后一行，dropped 表示前面的太长、已经丢掉。 */
export interface LogText { blocks: Block[]; last: AnsiLine; dropped: boolean }

const most = 2_000_000; // 页面上最多留这么多字，再多浏览器就卡了

/** 一段一段地收日志。写完的行只解析一次；没写完的最后一行每次重新看，进度条就在这一行上变。 */
export function createLogReader(limit = most): (part: string) => LogText {
  const parse = createAnsiParser();
  let now: LogText = { blocks: [], last: { text: "" }, dropped: false };
  let rest = "", size = 0, count = 0;
  return (part) => {
    const lines = (rest + part).split("\n");
    rest = lines.pop() ?? "";
    let { blocks, dropped } = now;
    if (lines.length) {
      const block = { id: count++, lines: lines.map((line) => parse(line)), size: lines.reduce((n, line) => n + line.length + 1, 0) };
      blocks = [...blocks, block];
      size += block.size;
      while (size > limit && blocks.length > 1) { size -= blocks[0].size; blocks = blocks.slice(1); dropped = true; }
    }
    now = { blocks, last: parse(rest, true), dropped };
    return now;
  };
}

/** 去掉控制码后的文字，复制用。 */
export const plainText = (log: LogText): string => [...log.blocks.flatMap((b) => b.lines), log.last].map((line) => line.text).join("\n");

const css = (x: AnsiStyle): CSSProperties => ({
  color: x.color, backgroundColor: x.background, fontWeight: x.bold ? 600 : undefined, fontStyle: x.italic ? "italic" : undefined,
  textDecorationLine: [x.underline && "underline", x.strike && "line-through"].filter(Boolean).join(" ") || undefined,
});

/** 没有颜色的文字连成一整段，几万行也只是一个文本节点。 */
const Lines = memo(function Lines({ lines, open }: { lines: AnsiLine[]; open?: boolean }) {
  const out: ReactNode[] = [];
  let plain = "";
  for (const line of lines) {
    for (const span of line.spans ?? [{ text: line.text, style: undefined }]) {
      if (!span.style) { plain += span.text; continue; }
      out.push(plain, <span key={out.length} style={css(span.style)}>{span.text}</span>);
      plain = "";
    }
    if (!open) plain += "\n";
  }
  return <>{out}{plain}</>;
});

export const LogLines = ({ log }: { log: LogText }) => <>{log.blocks.map((b) => <Lines key={b.id} lines={b.lines} />)}<Lines lines={[log.last]} open /></>;
