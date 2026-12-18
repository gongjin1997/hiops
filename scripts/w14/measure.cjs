// Runs in the browser, without importing product code or changing the page.
// Do not rely on getClientRects().length to decide whether a zero-height card exists.
module.exports = function measure() {
  const main = document.querySelector('main')
  const doc = document.scrollingElement
  const header = document.querySelector('header')
  const nav = document.querySelector('nav[aria-label="主导航"]')
  const style = (el) => getComputedStyle(el)
  const elementVisible = (e) => {
    if (typeof e.checkVisibility === 'function') {
      return e.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true })
    }
    if (!e.isConnected) return false
    const cs = style(e)
    if (cs.visibility === 'hidden' || cs.visibility === 'collapse') return false
    for (let p = e; p; p = p.parentElement) {
      const ps = style(p)
      if (ps.display === 'none' || ps.contentVisibility === 'hidden' || parseFloat(ps.opacity) === 0) return false
    }
    return true
  }
  const defined = (e) => e && elementVisible(e) && !e.closest('[hidden],[aria-hidden="true"],[inert]')
  const rect = (el) => el.getBoundingClientRect()
  const size = (el) => {
    const r = rect(el)
    return {
      left: Math.round(r.left),
      top: Math.round(r.top),
      width: Math.round(r.width),
      height: Math.round(r.height),
      bottomGap: Math.round(innerHeight - r.bottom),
      dx: el.scrollWidth - el.clientWidth,
      dy: el.scrollHeight - el.clientHeight,
    }
  }
  const label = (e) => {
    if (e === main) return 'main'
    if (e === doc) return 'document'
    const nodes = []
    for (let n = e; n && n !== main && nodes.length < 4; n = n.parentElement) {
      const cls = Array.from(n.classList)
        .filter((x) => !x.startsWith('css-'))
        .slice(0, 2)
        .map((x) => x.replace(/^_([^_]+)_.+$/, '$1'))
        .join('.')
      nodes.push(n.localName + (cls ? '.' + cls : '') + ':' + (1 + [...n.parentElement.children].indexOf(n)))
    }
    return nodes.reverse().join('>')
  }
  const visible = (e) => defined(e) && rect(e).width > 0 && rect(e).height > 0
  const items = main
    ? [main, ...main.querySelectorAll('*')].filter((e) => e instanceof HTMLElement && defined(e))
    : []
  const isClass = (e, keys) => [...e.classList].some((x) => keys.includes(x.replace(/^_([^_]+)_.+$/, '$1')))
  const isLegacyCard = (e) => isClass(e, ['card']) && (e.localName === 'section' || isClass(e, ['split', 'fill']))
  const isPanel = (e) => e.classList.contains('ant-card') && isClass(e, ['panel']) && !isClass(e, ['plain'])
  const isPanelRow = (e) => e.classList.contains('ant-flex') && isClass(e, ['row']) && !isClass(e, ['auto'])
  const isPanelBody = (e) => e.classList.contains('ant-card-body') && isClass(e, ['body'])
  const card = (e) => isLegacyCard(e) || isPanel(e)
  const cards = items.filter(
    (e) => card(e) || isClass(e, ['pane', 'rowFill', 'paneSide', 'paneFill', 'paneWide']),
  )
  const nodes = cards.map((e) => ({
    element: label(e),
    ...size(e),
    kind: isClass(e, ['pane', 'paneFill', 'paneSide', 'paneWide'])
      ? 'pane'
      : isClass(e, ['split'])
        ? 'split'
        : isClass(e, ['fill', 'rowFill'])
          ? 'fill'
          : 'card',
  }))
  // Only outer cards contribute to the 16px bottom gap. Nested cards have their own internal padding.
  const outer = cards.filter((e) => !cards.some((c) => c !== e && c.contains(e)))
  // For a stack of reports, the enclosing CardScroll owns the bottom edge,
  // not the last report that is currently outside the viewport.
  function boundary(e) {
    for (let p = e.parentElement; p && p !== main; p = p.parentElement) {
      if (isClass(p, ['scroll']) && ['auto', 'scroll'].includes(style(p).overflowY)) return p
    }
    return e
  }
  const bottoms = [...new Set(outer.filter(visible).map(boundary))].map((e) => size(e).bottomGap)
  const unaligned = []
  for (const group of items.filter((e) => isClass(e, ['rowFill']) || isPanelRow(e))) {
    const ends = [...group.children].filter(visible).map((c) => {
      const children = outer.filter((s) => (s === c || c.contains(s)) && visible(s))
      return size((children.length ? children[children.length - 1] : null) || c).bottomGap
    })
    if (ends.length > 1 && Math.max(...ends) - Math.min(...ends) > 1) unaligned.push(ends)
  }
  const scrolling = items.filter((e) => visible(e) && e.clientHeight && e.clientWidth)
  const scrollable = (v) => ['auto', 'scroll', 'overlay'].includes(v)
  const horizontal = scrolling.filter(
    (e) => scrollable(style(e).overflowX) && e.scrollWidth > e.clientWidth + 1,
  )
  const vertical = scrolling.filter(
    (e) => scrollable(style(e).overflowY) && e.scrollHeight > e.clientHeight + 1,
  )
  const nested = []
  for (const child of vertical)
    for (const parent of vertical)
      if (parent !== child && parent.contains(child)) nested.push([label(parent), label(child)])
  if (doc.scrollHeight > doc.clientHeight + 1) for (const v of vertical) nested.push(['document', label(v)])
  const leaks = scrolling.filter((e) => {
    if (e === main || !['TABLE', 'FORM', 'SECTION'].includes(e.tagName)) return false
    const r = rect(e),
      m = rect(main)
    if (r.left >= m.left - 1 && r.right <= m.right + 1) return false
    for (let n = e.parentElement; n && n !== main; n = n.parentElement)
      if (style(n).overflowX !== 'visible') return false
    return true
  })
  const clipTargets = items.filter(
    (e) =>
      (card(e) && isClass(e, ['split', 'fill', 'fit', 'panel'])) ||
      isClass(e, ['split', 'pane', 'paneSide', 'paneFill', 'paneWide']) ||
      isPanelBody(e),
  )
  const clipped = clipTargets.filter(
    (e) =>
      e.clientHeight > 0 &&
      ((style(e).overflowX === 'hidden' && e.scrollWidth > e.clientWidth + 1) ||
        (style(e).overflowY === 'hidden' && e.scrollHeight > e.clientHeight + 1)),
  )
  // Keep a geometric trace for inaccessible form controls inside hidden overflow.
  const occluded = []
  for (const panel of clipped) {
    const box = rect(panel)
    for (const el of panel.querySelectorAll('button,input,textarea,[role=button]')) {
      if (!visible(el)) continue
      const r = rect(el)
      if (r.top < box.bottom && r.left < box.right && r.bottom > box.top && r.right > box.left) continue
      let reachable = false
      for (let n = el.parentElement; n && n !== panel; n = n.parentElement) {
        if (vertical.includes(n) || horizontal.includes(n)) reachable = true
      }
      if (!reachable)
        occluded.push({
          tag: el.tagName,
          top: Math.round(r.top),
          bottom: Math.round(r.bottom),
          panelBottom: Math.round(box.bottom),
          action: el.tagName === 'BUTTON' ? el.innerText.trim().slice(0, 20) : '',
        })
    }
  }
  const mainRect = main && rect(main)
  // Visible text in the content area, with nonzero glyphs and a paintable ancestor chain.
  let glyphs = 0
  if (main) {
    const walker = document.createTreeWalker(main, NodeFilter.SHOW_TEXT)
    while (walker.nextNode()) {
      const text = walker.currentNode,
        el = text.parentElement,
        value = text.textContent.trim()
      if (!value || !visible(el) || ['STYLE', 'SCRIPT', 'NOSCRIPT'].includes(el.tagName)) continue
      const range = document.createRange()
      range.selectNodeContents(text)
      const r = range.getBoundingClientRect()
      if (
        r.width <= 0 ||
        r.height <= 0 ||
        r.right < mainRect.left ||
        r.left >= mainRect.right ||
        r.bottom < mainRect.top ||
        r.top >= mainRect.bottom
      )
        continue
      let ok = true
      for (let p = el; p && p !== main; p = p.parentElement) {
        const pr = rect(p)
        if (style(p).overflowY !== 'visible' && (pr.height < 1 || r.top >= pr.bottom || r.bottom <= pr.top)) {
          ok = false
          break
        }
        if (style(p).overflowX !== 'visible' && (pr.width < 1 || r.left >= pr.right || r.right <= pr.left)) {
          ok = false
          break
        }
      }
      if (ok) glyphs += value.length
      if (glyphs >= 120) break
    }
  }
  const text = (main?.innerText || '').trim()
  const inputs = items
    .filter(
      (e) =>
        visible(e) &&
        e.matches('input[placeholder],textarea[placeholder]') &&
        e.type !== 'password' &&
        !e.value,
    )
    .map((e) => e.placeholder)
    .filter(Boolean)
  const hints = Array.from(
    document.querySelectorAll('[role="alert"],[role="status"],.ant-message-notice,.ant-notification-notice'),
  )
    .filter(visible)
    .map((n) => n.innerText.trim())
    .filter(Boolean)
  const current = nav?.querySelector('a[aria-current="page"]')
  const tableColumnCells = (headerTitles, pattern) => {
    if (!main) return []
    const want = new Set(headerTitles)
    const out = []
    const collectPair = (thead, tbody) => {
      if (!thead || !tbody) return
      const headerRow = [...thead.querySelectorAll('tr')].pop()
      if (!headerRow) return
      const ths = [...headerRow.children].filter((c) => c.tagName === 'TH' || c.tagName === 'TD')
      const cols = []
      ths.forEach((th, idx) => {
        if (want.has((th.innerText || '').trim())) cols.push(idx)
      })
      if (!cols.length) return
      for (const tr of tbody.querySelectorAll('tr')) {
        if (tr.classList.contains('ant-table-measure-row') || tr.classList.contains('ant-table-placeholder')) continue
        if (!visible(tr)) continue
        const tds = [...tr.children].filter((c) => c.tagName === 'TD' || c.tagName === 'TH')
        for (const idx of cols) {
          const td = tds[idx]
          if (!td || !visible(td)) continue
          const val = (td.innerText || '').trim()
          if (val && pattern.test(val)) out.push(val)
        }
      }
    }
    const handled = new Set()
    for (const box of main.querySelectorAll('.ant-table-container')) {
      const thead = box.querySelector('.ant-table-header thead')
      const tbody = box.querySelector('.ant-table-body tbody')
      if (thead && tbody) {
        handled.add(thead)
        handled.add(tbody)
        collectPair(thead, tbody)
      }
    }
    for (const table of main.querySelectorAll('table')) {
      const thead = table.tHead
      if (!thead || handled.has(thead)) continue
      for (const tbody of table.tBodies) {
        if (!handled.has(tbody)) collectPair(thead, tbody)
      }
    }
    return out
  }
  const dictCategoryCodes = []
  if (main) {
    for (const li of main.querySelectorAll('ul li')) {
      if (!visible(li)) continue
      const spans = [...li.querySelectorAll('span')].filter(visible)
      const labelEl = spans.find((el) => isClass(el, ['label']))
      const hintEl = spans.find((el) => isClass(el, ['hint']) && labelEl && el.parentElement === labelEl.parentElement)
      if (!labelEl || !hintEl) continue
      const labelText = (labelEl.innerText || '').trim()
      const hintText = (hintEl.innerText || '').trim()
      if (/[\u4e00-\u9fff]/.test(labelText) && /^[A-Za-z][A-Za-z0-9_.-]{1,63}$/.test(hintText)) {
        dictCategoryCodes.push(hintText)
      }
    }
  }
  const slots = {
    modelCodes: tableColumnCells(['编码'], /^[a-z][a-z0-9_]{1,63}$/),
    artifactPathRules: tableColumnCells(
      ['对象存储路径规则', '镜像仓库路径规则'],
      /^\{[a-z][a-z0-9_]*\}(?:[/:.-](?:\{[a-z][a-z0-9_]*\}|[a-z0-9_.-]+))+\/?$/,
    ),
    auditObjectShortIds: tableColumnCells(
      ['对象'],
      /^(?:Salt\s+)?[\u4e00-\u9fff][\u4e00-\u9fff /]* · [0-9a-f]{8}…$/i,
    ),
    dictCategoryCodes,
  }
  const list = (es) => es.map((e) => ({ element: label(e), ...size(e) }))
  return {
    width: innerWidth,
    height: innerHeight,
    lang: document.documentElement.lang,
    doc: size(doc),
    main: main ? size(main) : null,
    header: header ? size(header) : null,
    sidebar: nav ? size(nav) : null,
    cards: nodes,
    outerBottoms: bottoms,
    unaligned,
    occluded,
    horizontal: list(horizontal),
    vertical: list(vertical),
    nested,
    leaks: list(leaks),
    clipped: list(clipped),
    visibleChars: glyphs,
    bodyChars: text.length,
    loading: !!document.querySelector(
      'main [aria-busy="true"],main .ant-skeleton,main .ant-spin-spinning,main [role="progressbar"]',
    ),
    crumb: header?.querySelector('nav[aria-label="当前位置"]')?.innerText?.replace(/\s*\/\s*/g, '/') || '',
    heading: header?.querySelector('h1')?.innerText || '',
    shellText: [header?.innerText || '', nav?.innerText || ''].join('\n'),
    scope: header?.querySelector('button[aria-haspopup="listbox"]')?.innerText || '',
    current: current?.getAttribute('href') || '',
    linkName: current?.innerText || '',
    title: document.title,
    text,
    hints,
    inputs,
    slots,
  }
}
