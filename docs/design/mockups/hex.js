// 蜂窝图生成器（设计稿用）。每格一台主机或一个执行目标，尖顶六边形按行错位排列，格子之间留 2px 底色缝。
// 用法：hiHex(容器, { mode, groups: [{ name, items: [{ id, s, name, ip, why }] }], size, hover, selected, onlyBad, cols })
//   mode：node 节点状态 / run 执行进度 / check 检查结果 / version 版本分布；s 是该模式下的状态键。
//   size：格子宽度（对边距离）。≤200 台用 28，200–1000 台用 16，1000–5000 台用 10（缝改 1px），更多时按模块聚合。
// 规则见 DESIGN.md 5.36。
(() => {
  const SQ3 = Math.sqrt(3);
  // 状态 → [名称, 画法]。画法决定填充和格内记号；颜色只取 tokens.css 的蜂窝图令牌和图表前三个分类色
  const MODES = {
    node: [["ok", "正常", "ok"], ["warn", "告警", "warn"], ["err", "失联", "err"], ["idle", "未接入", "idle"]],
    run: [["ok", "成功", "ok"], ["run", "执行中", "run"], ["err", "失败", "err"], ["wait", "等待", "idle"], ["skip", "跳过", "skip"]],
    check: [["ok", "通过", "ok"], ["warn", "警告", "warn"], ["err", "不通过", "err"], ["idle", "未检查", "idle"]],
    version: [["v1", "目标版本", "c1"], ["v2", "上一版本", "c2"], ["v3", "其他版本", "c3"], ["idle", "未登记", "idle"]],
  };
  const FILL = { ok: "var(--hi-hex-ok)", run: "var(--hi-hex-run)", warn: "var(--hi-hex-warn)", err: "var(--hi-hex-err)", idle: "var(--hi-hex-idle)", skip: "var(--hi-hex-idle)", c1: "var(--hi-chart-1)", c2: "var(--hi-chart-2)", c3: "var(--hi-chart-3)" };
  const BAD = new Set(["err", "warn"]);

  // 尖顶六边形路径，圆角 rc
  const hexPath = (cx, cy, r, rc) => {
    const v = Array.from({ length: 6 }, (_, k) => { const a = (Math.PI / 180) * (-90 + 60 * k); return [cx + r * Math.cos(a), cy + r * Math.sin(a)]; });
    const t = Math.min(0.45, rc / r);
    const lerp = (p, q, f) => [p[0] + (q[0] - p[0]) * f, p[1] + (q[1] - p[1]) * f];
    let d = "";
    for (let k = 0; k < 6; k++) {
      const p = v[k], prev = v[(k + 5) % 6], next = v[(k + 1) % 6];
      const a = lerp(p, prev, t), b = lerp(p, next, t);
      d += (k ? "L" : "M") + a[0].toFixed(2) + " " + a[1].toFixed(2) + "Q" + p[0].toFixed(2) + " " + p[1].toFixed(2) + " " + b[0].toFixed(2) + " " + b[1].toFixed(2);
    }
    return d + "Z";
  };

  // 格内记号：只在格子不小于 16px 时画，给色觉障碍和打印留一条不靠颜色的线索
  const glyph = (kind, cx, cy, w) => {
    if (w < 16) return "";
    const g = w * 0.26;
    if (kind === "err") return `<rect x="${(cx - g / 2).toFixed(2)}" y="${(cy - g / 2).toFixed(2)}" width="${g.toFixed(2)}" height="${g.toFixed(2)}" rx="1" fill="var(--hi-color-bg-container)"/>`;
    if (kind === "warn") return `<rect x="${(cx - g / 2).toFixed(2)}" y="${(cy - g / 2).toFixed(2)}" width="${g.toFixed(2)}" height="${g.toFixed(2)}" rx="1" fill="var(--hi-color-text)" transform="rotate(45 ${cx.toFixed(2)} ${cy.toFixed(2)})"/>`;
    if (kind === "run") { const rr = w * 0.17, sw = Math.max(1.5, w * 0.07), c = 2 * Math.PI * rr; return `<circle cx="${cx.toFixed(2)}" cy="${cy.toFixed(2)}" r="${rr.toFixed(2)}" fill="none" stroke="var(--hi-color-bg-container)" stroke-width="${sw.toFixed(2)}" stroke-linecap="round" stroke-dasharray="${(c * 0.7).toFixed(2)} ${(c * 0.3).toFixed(2)}" transform="rotate(-90 ${cx.toFixed(2)} ${cy.toFixed(2)})"/>`; }
    return "";
  };

  const cell = (kind, cx, cy, r, w, cls) => {
    const rc = Math.max(1, w * 0.08);
    const hollow = kind === "idle" || kind === "skip";
    const stroke = hollow ? ` stroke="var(--hi-hex-idle-border)" stroke-width="1.5"${kind === "skip" ? ' stroke-dasharray="2.5 2"' : ""}` : "";
    const rr = hollow ? r - 0.75 : r;
    return `<path class="cell ${cls}" d="${hexPath(cx, cy, rr, rc)}" fill="${FILL[kind]}"${stroke}/>` + glyph(kind, cx, cy, w);
  };

  window.hiHexKinds = mode => MODES[mode];

  // 图例：可点击的状态开关，带数量。关掉的状态在图里变淡，不是消失
  window.hiHexLegend = (el, mode, counts, off = []) => {
    el.classList.add("hex-legend");
    el.innerHTML = MODES[mode].map(([key, label, kind]) => {
      const sw = `<svg viewBox="0 0 14 16" aria-hidden="true">${cell(kind, 7, 8, 7, 12, "")}</svg>`;
      return `<span class="li ${off.includes(key) ? "off" : ""}" role="button" aria-pressed="${!off.includes(key)}">${sw}${label}<b>${counts[key] || 0}</b></span>`;
    }).join("");
  };

  window.hiHex = (el, opt) => {
    const mode = opt.mode || "node";
    const kinds = Object.fromEntries(MODES[mode].map(([k, l, kind]) => [k, [l, kind]]));
    const w = opt.size || 16, gap = w <= 10 ? 1 : 2;
    const R = w / SQ3, r = R - gap / SQ3, pitchY = 1.5 * R;
    const sel = new Set(opt.selected || []);
    el.classList.add("hex-wrap");
    el.style.position = "relative";
    // 分组可以排成多列（gridCols）；每组按自己那一列的宽度折行
    const colsN = opt.gridCols || 1, colGap = 40;
    if (colsN > 1) Object.assign(el.style, { display: "grid", gridTemplateColumns: `repeat(${colsN}, minmax(0, 1fr))`, gap: `24px ${colGap}px`, alignItems: "start" });
    const width = ((opt.width || el.clientWidth) - (colsN - 1) * colGap) / colsN;
    const html = [];
    let tip = null;
    const total = { n: 0 };
    for (const g of opt.groups) {
      const items = opt.badFirst ? [...g.items].sort((a, b) => (BAD.has(kinds[b.s][1]) - BAD.has(kinds[a.s][1]))) : g.items;
      const cols = opt.cols || Math.max(1, Math.floor((width - w / 2) / w));
      const rows = Math.ceil(items.length / cols);
      const h = 2 * R + (rows - 1) * pitchY;
      const svgW = Math.min(width, cols * w + (rows > 1 ? w / 2 : 0));
      let body = "", rings = "";
      items.forEach((it, i) => {
        const row = Math.floor(i / cols), col = i % cols;
        const cx = w / 2 + col * w + (row % 2 ? w / 2 : 0), cy = R + row * pitchY;
        const kind = kinds[it.s][1];
        const dim = opt.onlyBad && !BAD.has(kind) ? "dim" : "";
        body += cell(kind, cx, cy, r, w, dim);
        if (sel.has(it.id)) rings += `<path d="${hexPath(cx, cy, r + 2.5, Math.max(1, w * 0.1))}" fill="none" stroke="var(--hi-color-primary)" stroke-width="2"/>`;
        if (opt.hover === it.id) {
          rings += `<path d="${hexPath(cx, cy, r + 2, Math.max(1, w * 0.1))}" fill="none" stroke="var(--hi-color-text-secondary)" stroke-width="1.5"/>`;
          tip = { it, g, cx, cy, kind, label: kinds[it.s][0], gi: html.length };
        }
      });
      const bad = items.filter(it => kinds[it.s][1] === "err").length, warn = items.filter(it => kinds[it.s][1] === "warn").length;
      const run = items.filter(it => kinds[it.s][1] === "run").length;
      const extra = [bad ? `<span class="bad">${opt.badText || "异常"} ${bad}</span>` : "", warn ? `<span class="bad warn">${opt.warnText || "告警"} ${warn}</span>` : "", run ? `<span>执行中 ${run}</span>` : "", g.note ? `<span>${g.note}</span>` : ""].filter(Boolean).join("<span>·</span>");
      html.push(`<div class="hex-group" data-g="${html.length}"><div class="hex-group-head"><b>${g.name}</b><span>${items.length} ${opt.unit || "台"}</span>${extra ? "<span>·</span>" + extra : ""}</div><svg class="hex-svg" width="${svgW.toFixed(1)}" height="${h.toFixed(1)}" viewBox="0 0 ${svgW.toFixed(1)} ${h.toFixed(1)}" role="img" aria-label="${g.name}：${items.length} ${opt.unit || "台"}${bad ? `，${opt.badText || "异常"} ${bad}` : ""}">${body}${rings}</svg></div>`);
      total.n += items.length;
    }
    el.innerHTML = html.join("");
    if (tip) {
      const gEl = el.querySelector(`[data-g="${tip.gi}"] svg`);
      const box = gEl.getBoundingClientRect(), host = el.getBoundingClientRect();
      const x = box.left - host.left + tip.cx, y = box.top - host.top + tip.cy;
      const t = document.createElement("div");
      t.className = "hex-tip";
      const st = { ok: "success", warn: "warning", err: "error", run: "processing", idle: "", skip: "" }[tip.kind] ?? "";
      t.innerHTML = `<div class="h">${tip.it.name}<span class="mono">${tip.it.ip || ""}</span></div><div class="r"><span class="status ${st}">${tip.label}</span></div>${tip.it.why ? `<div class="m" style="color:var(--hi-color-text)">${tip.it.why}</div>` : ""}${tip.it.meta ? `<div class="m">${tip.it.meta}</div>` : ""}<div class="k">${tip.g.name}<br>${opt.tipHint || "点击查看详情，Shift 加选"}</div>`;
      el.append(t);
      const tw = 248, right = x + w + tw < el.clientWidth;
      t.style.left = (right ? x + w * 0.8 : x - w * 0.8 - tw) + "px";
      t.style.top = Math.max(0, y - 20) + "px";
    }
  };
})();
