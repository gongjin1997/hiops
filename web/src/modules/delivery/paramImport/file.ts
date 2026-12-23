import L from "./messages.json";

export type FileFormat = "csv" | "json";
export const fileLimit = 4 << 20;
export const bodyLimit = 2 << 20;
export const count = (text: string, n: number) => text.replace("{n}", String(n));

export function sample(kind: "global" | "service") {
  const extra = kind === "service" ? ["mapping,", "orders,", "billing,"] : ["", "", ""];
  return "\uFEFF" + [
    extra[0] + "key,value,appid,sensitive,description",
    extra[1] + 'region,north,,false,"example, local"',
    extra[2] + "timeout,30,ALL,false,seconds",
  ].join("\r\n") + "\r\n";
}

export function position(format: FileFormat, n: number) {
  return count(format === "csv" ? L.linePosition : L.indexPosition, n);
}

export class FileProblem extends Error {}

export function readLocalFile(file: File, signal: AbortSignal): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    const stop = () => reader.abort();
    signal.addEventListener("abort", stop, { once: true });
    reader.onloadend = () => signal.removeEventListener("abort", stop);
    reader.onabort = reader.onerror = () => reject(new FileProblem(L.unreadable));
    reader.onload = () => {
      try {
        resolve(new TextDecoder("utf-8", { fatal: true }).decode(reader.result as ArrayBuffer));
      } catch {
        reject(new FileProblem(L.unreadable));
      }
    };
    reader.readAsArrayBuffer(file);
  });
}

// Track the starting physical line, including blank lines and CRLF inside quoted fields.
function* csvRows(text: string) {
  let offset = 0, line = 1;
  const cell = /"([^"]*(?:""[^"]*)*)"|([^",\r\n]*)/y;
  while (offset < text.length) {
    const start = line;
    const cells: string[] = [];
    const fail = (reason: string) => new FileProblem(position("csv", start) + " · " + reason);
    for (;;) {
      cell.lastIndex = offset;
      const match = cell.exec(text);
      if (!match) throw fail(L.csv);
      const value = match[1] === undefined ? match[2] : match[1].replaceAll('""', '"');
      cells.push(value);
      line += value.match(/\r\n?|\n/g)?.length ?? 0;
      offset = cell.lastIndex;
      const delimiter = text[offset];
      if (delimiter === ",") {
        if (cells.length >= 6) throw fail(L.width);
        offset++;
        continue;
      }
      if (delimiter === "\r" || delimiter === "\n") {
        offset += text.startsWith("\r\n", offset) ? 2 : 1;
        line++;
      } else if (delimiter !== undefined) throw fail(L.csv);
      break;
    }
    if (cells.length > 1 || cells[0].trim()) yield { start, cells };
  }
}

export function isRecord(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === "object" && !Array.isArray(value);
}

function jsonRows(text: string): unknown[] {
  let data: unknown;
  try { data = JSON.parse(text); } catch { throw new FileProblem(L.json); }
  if (isRecord(data) && Object.keys(data).length === 1) data = data.items;
  if (!Array.isArray(data)) throw new FileProblem(L.json);

  // JSON.parse alone silently keeps the last duplicate (including escaped property names).
  const stack: Set<string>[] = [];
  const colon = /\s*:/y;
  for (const token of text.matchAll(/"(?:[^"\\]|\\.)*"|[{}]/g)) {
    if (token[0] === "{") {
      if (stack.length >= 2) throw new FileProblem(L.json);
      stack.push(new Set());
    } else if (token[0] === "}") stack.pop();
    else {
      colon.lastIndex = token.index + token[0].length;
      if (!colon.test(text)) continue;
      const key: string = JSON.parse(token[0]);
      const fields = stack[stack.length - 1];
      if (fields.has(key)) throw new FileProblem(L.duplicateField);
      fields.add(key);
    }
  }
  return data;
}

export function* records(text: string, format: FileFormat, allowed: string[]) {
  if (!text.trim()) throw new FileProblem(L.empty);
  if (format === "json") {
    for (const [i, record] of jsonRows(text).entries()) yield { number: i + 1, record };
    return;
  }
  let header: string[] | undefined;
  for (const { start, cells } of csvRows(text.replace(/^\uFEFF/, ""))) {
    if (!header) {
      header = cells.map(c => c.trim());
      if (new Set(header).size !== header.length || header.some(c => !allowed.includes(c))) {
        throw new FileProblem(position(format, start) + " · " + L.header);
      }
      continue;
    }
    if (cells.length !== header.length) {
      yield { number: start, record: undefined };
      continue;
    }
    const row: Record<string, unknown> = {};
    header.forEach((name, i) => {
      const value = cells[i];
      if (name !== "sensitive" && name !== "encrypt") row[name] = value;
      else if (value.trim()) {
        const flag = value.trim().toLowerCase();
        row[name] = flag === "true" || flag === "false" ? flag === "true" : value;
      }
    });
    yield { number: start, record: row };
  }
}
