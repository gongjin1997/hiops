// W14 F. Each result is local to a role, leaf key and viewport.
const allow = new Set(
  'API HTTP HTTPS TCP UDP SSH TLS SSL DNS IP URL URI ID UI SQL CSV YAML JSON XML UUID SSO OIDC LDAP MFA OTP SMTP SMTPs Webhook OAuth OIDC OAuth2 OAuth2.0 Token JWT SDK OpenAPI KiB MiB GiB TiB KB MB GB TB B ms CPU GPU RAM JVM PID PostgreSQL MySQL Oracle Redis Linux Windows macOS Docker Kubernetes K8s K8S hiops-agent Agent Salt Minion Bash Shell PowerShell Python Nginx Helm NTP S3 OCI RPM DEB GET PUT POST PATCH DELETE HEAD WebSocket SSE SHA SHA256 SHA-256 SHA-512 AES RSA PEM PEMs UTF-8 UTF8 Ctrl Shift Enter Esc Tab Alt Space Backspace Del Home End PgUp PgDn F1 UTC GMT IANA Asia Shanghai UTC+8 N/A MFA QR TOTP ACL CIDR IPv4 IPv6 VIP NAT YAML XLSX Excel PDF CDN ECS YAML YML DNS QPS TPS SSL TLS FTP SFTP SSE Java ZIP TAR OK P50 P90 P95 P99 M1 M2 M3'.split(
    /\s+/,
  ),
)
const perPage = {
  'system.users': ['admin', 'inspection'],
  'system.oplogs': ['admin', 'inspection'],
  audit: ['admin', 'inspection'],
  'system.integrations': ['Access', 'Key', 'Secret', 'us-east-1', 'hiops-artifacts'],
}
const dev =
  /\b(?:P\d{1,2}[-－]\d{1,3}|[WBDGUESZN]\d{2,3}|ISS-\d{1,4})\b|待后端|暂未接入|尚未接入|这个页面正在重写|未接入后端|开发清单|占位页面/gi
const retired = /审批中心|角色权限|切换角色|计划审批|脚本批准|现场准备进度/
const denied =
  /没有权限访问此页面|没有权限查看|无权访问|权限不足|没有访问权限|暂无权限|无权限查看|此环境已不可访问|尚未分配环境/
const errors =
  /页面出错了|页面不存在|读取失败|加载失败|获取失败|请求失败|网络错误|发生错误|服务器错误|操作未完成|服务器内部错误|未能加载|系统异常|请求超时|访问失败|接口异常/
const english =
  /\b(?:unauthorized|forbidden|permission denied|access denied|request failed|error|unexpected|undefined|null|exception|failed to fetch|not found|loading|unknown|internal server|no data|please|invalid|cannot|network error|timeout|bad request|try again)\b/i
const code =
  /\b(?:default|staging|production|development|unconfirmed|succeeded|pending|cancelled|[a-z][a-z0-9]*_[\w]+|[a-z][a-z0-9]*\.[a-z][a-z0-9_.-]*:[a-z]+|[a-z][a-z]+[A-Z][a-z][a-zA-Z]+)\b/g
const ids = /\b[0-9a-f]{32}\b/gi
const shortIds = /(?<![0-9A-Za-z_])[0-9a-f]{8,}…/gi
const iso = /\d{4}-\d\d-\d\dT\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z|[+-]\d\d:\d\d)?/g
const modelCodeSlot = /^[a-z][a-z0-9_]{1,63}$/
const dictCodeSlot = /^[A-Za-z][A-Za-z0-9_.-]{1,63}$/
const artifactPathRuleSlot = /^\{[a-z][a-z0-9_]*\}(?:[/:.-](?:\{[a-z][a-z0-9_]*\}|[a-z0-9_.-]+))+\/?$/
const auditObjectShortIdSlot = /^(?:Salt\s+)?[\u4e00-\u9fff][\u4e00-\u9fff /]* · [0-9a-f]{8}…$/i

function makeSlotCounts(values, pattern) {
  const map = new Map()
  if (!Array.isArray(values)) return map
  for (const raw of values) {
    const v = typeof raw === 'string' ? raw.trim() : ''
    if (!v || !pattern.test(v)) continue
    map.set(v, (map.get(v) || 0) + 1)
  }
  return map
}

function takeSlot(map, value) {
  const n = map.get(value) || 0
  if (n <= 0) return false
  if (n === 1) map.delete(value)
  else map.set(value, n - 1)
  return true
}

function wording(lines, key = '', slots = null) {
  const hits = [],
    known = new Set(),
    seen = new Set()
  const isAuditPage = key === 'system.oplogs' || key === 'audit'
  const modelCodes = key === 'assets.models' ? makeSlotCounts(slots?.modelCodes, modelCodeSlot) : new Map()
  const dictCategoryCodes =
    key === 'config.dictionaries' ? makeSlotCounts(slots?.dictCategoryCodes, dictCodeSlot) : new Map()
  const artifactPathRules =
    key === 'delivery.rules' ? makeSlotCounts(slots?.artifactPathRules, artifactPathRuleSlot) : new Map()
  const auditObjectShortIds = isAuditPage
    ? makeSlotCounts(slots?.auditObjectShortIds, auditObjectShortIdSlot)
    : new Map()
  const add = (type, token, line) => {
    const sig = type + ' ' + token
    if (seen.has(sig)) return
    seen.add(sig)
    const i = Math.max(0, line.indexOf(token) - 22)
    hits.push({ type, token: token.slice(0, 70), sample: line.slice(i, i + 92) })
  }
  for (let line of lines
    .flatMap((t) => (t || '').split(/[\n\t]/))
    .map((l) => l.trim())
    .filter(Boolean)) {
    // Only consume structured cells that were extracted from their exact DOM column/slot
    // and satisfy strict syntax rules; multiset counts preserve duplicates elsewhere on the page.
    if (
      takeSlot(modelCodes, line) ||
      takeSlot(dictCategoryCodes, line) ||
      takeSlot(artifactPathRules, line) ||
      takeSlot(auditObjectShortIds, line)
    ) {
      known.add(line)
      continue
    }
    // Restrict product examples to the paths and controls which actually use them.
    // Never remove the rest of a line (e.g. an error following a filename).
    if (['ops.collect', 'ops.dispatch'].includes(key) && (line.startsWith('例如 ') || line.startsWith('/'))) {
      line = line.replace(
        /\/(?:opt\/hiops\/files\/app\/error\.log|var\/log\/app\/error\.log|etc\/app\/config\.ini|opt\/app\/env\.sh)(?=\s|$|，|。)/g,
        ' ',
      )
    }
    if (key === 'ops.collect') {
      line = line
        .replace(/(^|[\s，。、；：（「“])\/(?:opt\/hiops\/files\/|var\/log|etc)(?=\s|$|[，。、；：）」”])/g, '$1 ')
        .replace(/以\s*root\s*运行/g, '以 运行')
    }
    if (!line.trim()) continue
    if (key === 'config.dictionaries' && /^[-drwx]{9,10}$/.test(line)) continue
    const patterns = [
      ['development', dev],
      ['id32', ids],
      ['isoTime', iso],
      ['retired', retired],
      ['permission', denied],
      ['errorText', errors],
      ['englishMessage', english],
    ]
    if (isAuditPage) patterns.push(['idShort', shortIds])
    for (const [type, pattern] of patterns) {
      for (const token of line.match(pattern) || []) add(type, token, line)
    }
    // The menu editor deliberately displays console paths. Do not suppress
    // user-facing labels, identifiers, full English messages or query errors.
    const literal = (
      key === 'system.menus'
        ? line.replace(/\/console\/(?:env\/(?:\{env\}|main)|admin)(?:\/[a-z0-9-]+)*/g, ' ')
        : isAuditPage
          ? line.replace(shortIds, ' ')
          : line
    )
      .replace(/https?:\/\/[^\s，。；）]+/g, ' ')
      .replace(/\bv?\d+(?:\.\d+){1,3}\b/g, ' ')
    const tokens =
      literal.match(/\b[A-Za-z][a-zA-Z0-9_-]*(?:\.[a-zA-Z_][a-zA-Z0-9_-]*)*(?::[a-zA-Z]+)?\b/g) || []
    for (const token of tokens) {
      if (allow.has(token) || perPage[key]?.includes(token)) {
        known.add(token)
        continue
      }
      if (/^(?:[vV]\d+|[A-Z]|[KMGT]?i?B|[kMG]Hz)$/.test(token)) {
        known.add(token)
        continue
      }
      if (token.match(code) || /^[a-z][a-z0-9]+(?:[.:-][a-z0-9]+)+$/.test(token)) {
        add('internalCode', token, line)
      } else if (!token.match(dev) && !token.match(ids) && !line.match(iso)) {
        add('englishWord', token, line)
      }
    }
  }
  return { hits, allowed: [...known].sort() }
}

function layout(m) {
  const issues = []
  if (!m.main || m.main.height <= 1 || m.visibleChars === 0 || m.bodyChars === 0) issues.push('blank')
  if (m.loading) issues.push('loading')
  if (m.doc.dx > 1 || m.main?.dx > 1 || m.horizontal.length || m.leaks.length) issues.push('horizontal')
  if (m.doc.dy > 1 || m.main?.dy > 1) issues.push('pageScroll')
  if (m.nested.length) issues.push('doubleScroll')
  if (m.cards.some((c) => c.width <= 1 || c.height <= 2)) issues.push('collapsed')
  if (!m.outerBottoms.length) issues.push('cardMissing')
  else if (Math.abs(Math.min(...m.outerBottoms) - 16) > 1) issues.push('cardBottom')
  if (m.clipped.length) issues.push('clipped')
  if (m.unaligned?.length) issues.push('columnBottom')
  if (m.header?.height !== 56 || m.sidebar?.width !== 240) issues.push('shell')
  return issues
}

function classify(row) {
  const issues = new Set(row.layout || [])
  for (const hit of row.hits || []) issues.add(hit.type)
  for (const e of row.requests || []) {
    if (e.status === 401 || e.status === 403) issues.add('permission')
    if (e.status >= 400) issues.add('http' + Math.floor(e.status / 100) + 'xx')
    if (e.failed && !e.aborted) issues.add('network')
    if (e.external) issues.add('external')
    if (e.status === null && !e.failed) issues.add('noResponse')
    if (e.apiOutsideV1) issues.add('apiVersion')
    if (e.wrongEnvironment) issues.add('environment')
  }
  if (row.pageErrors?.length) issues.add('pageError')
  if (row.console?.length) issues.add('consoleError')
  for (const issue of row.actions || []) issues.add(issue)
  return [...issues].sort()
}
module.exports = { layout, wording, classify }
