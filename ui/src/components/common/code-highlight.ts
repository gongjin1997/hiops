/** 极简的代码着色：只认 json / yaml / bash(shell) / ini 里最常见的几类记号，够后台展示用，不引第三方库 */
export type TokenKind =
  'plain' | 'key' | 'string' | 'number' | 'keyword' | 'comment' | 'prompt' | 'flag'
export interface Token {
  text: string
  kind: TokenKind
}

function push(out: Token[], text: string, kind: TokenKind) {
  if (!text) return
  const last = out[out.length - 1]
  if (last && last.kind === kind) last.text += text
  else out.push({ text, kind })
}

function scan(line: string, rules: Array<[RegExp, TokenKind]>): Token[] {
  const out: Token[] = []
  let i = 0
  outer: while (i < line.length) {
    for (const [re, kind] of rules) {
      re.lastIndex = i
      const m = re.exec(line)
      if (m && m.index === i && m[0]) {
        push(out, m[0], kind)
        i += m[0].length
        continue outer
      }
    }
    push(out, line[i]!, 'plain')
    i++
  }
  return out
}

const JSON_RULES: Array<[RegExp, TokenKind]> = [
  [/"(?:[^"\\]|\\.)*"(?=\s*:)/y, 'key'],
  [/"(?:[^"\\]|\\.)*"/y, 'string'],
  [/-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/y, 'number'],
  [/\b(?:true|false|null)\b/y, 'keyword'],
]
const YAML_RULES: Array<[RegExp, TokenKind]> = [
  [/#.*$/y, 'comment'],
  [/^\s*-?\s*[\w.-]+(?=\s*:)/y, 'key'],
  [/"(?:[^"\\]|\\.)*"|'[^']*'/y, 'string'],
  [/\b-?\d+(?:\.\d+)?[a-z]{0,2}\b/y, 'number'],
  [/\b(?:true|false|null|yes|no|on|off)\b/y, 'keyword'],
]
const INI_RULES: Array<[RegExp, TokenKind]> = [
  [/[;#].*$/y, 'comment'],
  [/^\s*\[[^\]]*\]/y, 'keyword'],
  [/^\s*[\w.-]+(?=\s*=)/y, 'key'],
  [/"(?:[^"\\]|\\.)*"/y, 'string'],
  [/\b\d+(?:\.\d+)?\b/y, 'number'],
]
const SHELL_RULES: Array<[RegExp, TokenKind]> = [
  [/(?:^|\s)#.*$/y, 'comment'],
  [/^\s*\$\s/y, 'prompt'],
  [/"(?:[^"\\]|\\.)*"|'[^']*'/y, 'string'],
  [/(?<=\s)--?[\w-]+/y, 'flag'],
  [/\$\{?\w+\}?/y, 'key'],
  [/\b(?:sudo|cd|export|if|then|fi|for|do|done|echo|exit)\b/y, 'keyword'],
]

export function highlightCode(code: string, language?: string): Token[][] {
  const lang = (language ?? '').toLowerCase()
  const rules =
    lang === 'json'
      ? JSON_RULES
      : lang === 'yaml' || lang === 'yml'
        ? YAML_RULES
        : lang === 'ini' || lang === 'toml' || lang === 'conf' || lang === 'properties'
          ? INI_RULES
          : lang === 'bash' || lang === 'sh' || lang === 'shell'
            ? SHELL_RULES
            : null
  return code
    .split('\n')
    .map((line) => (rules ? scan(line, rules) : [{ text: line, kind: 'plain' }]))
}
