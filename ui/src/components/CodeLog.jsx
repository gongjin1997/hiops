// 代码编辑器、只读代码、行级差异对比、日志查看器、复制文本与一次性凭证（DESIGN.md 5.28, 5.29, 5.32）。
import React, { useMemo, useState } from "react";
import { Button, Icon, IconButton } from "./Button";
import { Alert } from "./PageState";
import { Switch } from "./Form";
import { useToast } from "./Overlay";
import { truncateMiddle } from "../lib/format";

export function CopyText({ text, display, mono = true, truncate = false }) {
  const toast = useToast();
  if (!text) return <span>—</span>;
  const shown = display || (truncate ? truncateMiddle(text) : text);

  async function copy() {
    try {
      await navigator.clipboard.writeText(String(text));
      toast.success("已复制");
    } catch {
      toast.info(String(text));
    }
  }

  return (
    <span style={{ display: "inline-flex", alignItems: "center", gap: 4, maxWidth: "100%" }}>
      <span className={mono ? "mono truncate" : "truncate"} title={String(text)}>{shown}</span>
      <IconButton icon="copy" label="复制" size="sm" onClick={copy} />
    </span>
  );
}

export function CodeViewer({ code = "", language = "text", wrap = true, flush = false }) {
  const toast = useToast();
  const lines = useMemo(() => String(code || "").split("\n"), [code]);

  async function copy() {
    try {
      await navigator.clipboard.writeText(String(code || ""));
      toast.success("已复制代码");
    } catch {
      toast.error("复制失败");
    }
  }

  return (
    <div className={`code ${wrap ? "wrap" : ""} ${flush ? "flush" : ""}`.trim()}>
      {!flush ? (
        <div className="code-box-head">
          <span className="mono">{language}</span>
          <IconButton icon="copy" label="复制代码" size="sm" style={{ marginLeft: "auto" }} onClick={copy} />
        </div>
      ) : null}
      <div style={{ padding: "8px 0", overflow: "auto", maxHeight: 420 }}>
        {lines.map((line, i) => (
          <div key={i} className="ln">
            <span className="n num">{i + 1}</span>
            <span className="c">{line || " "}</span>
          </div>
        ))}
      </div>
    </div>
  );
}

export function CodeEditor({ value = "", onChange, language = "yaml", placeholder = "在此输入内容", readOnly = false, minHeight = 240 }) {
  const toast = useToast();
  const [full, setFull] = useState(false);

  async function copy() {
    try {
      await navigator.clipboard.writeText(String(value || ""));
      toast.success("已复制");
    } catch {
      toast.error("复制失败");
    }
  }

  const box = (
    <div className="code-box" style={full ? { position: "fixed", inset: 24, zIndex: "var(--hi-z-overlay)" } : undefined}>
      <div className="code-box-head">
        <span className="mono">{language}</span>
        <span className="hint num" style={{ marginLeft: "auto" }}>{String(value || "").length} 字符</span>
        <IconButton icon="copy" label="复制" size="sm" onClick={copy} />
        <IconButton icon={full ? "close" : "maximize"} label={full ? "退出全屏" : "全屏编辑"} size="sm" onClick={() => setFull((v) => !v)} />
      </div>
      <textarea
        value={value}
        readOnly={readOnly}
        placeholder={placeholder}
        style={{ minHeight: full ? "calc(100vh - 120px)" : minHeight }}
        onChange={(e) => onChange && onChange(e.target.value)}
      />
    </div>
  );
  return box;
}

export function DiffViewer({ before = "", after = "", title }) {
  const rows = useMemo(() => {
    const a = String(before || "").split("\n");
    const b = String(after || "").split("\n");
    const out = [];
    const max = Math.max(a.length, b.length);
    for (let i = 0; i < max; i += 1) {
      if (a[i] === b[i]) {
        out.push({ kind: "same", text: a[i] ?? "" });
      } else {
        if (a[i] !== undefined) out.push({ kind: "del", text: a[i] });
        if (b[i] !== undefined) out.push({ kind: "add", text: b[i] });
      }
    }
    return out;
  }, [before, after]);

  return (
    <div className="code">
      {title ? <div className="code-box-head"><strong>{title}</strong></div> : null}
      <div style={{ maxHeight: 360, overflow: "auto", padding: "6px 0" }}>
        {rows.map((r, i) => (
          <div key={i} className={`diff-line ${r.kind}`}>
            <span className="sign">{r.kind === "add" ? "+" : r.kind === "del" ? "−" : " "}</span>
            <span>{r.text || " "}</span>
          </div>
        ))}
      </div>
    </div>
  );
}

export function LogViewer({ lines = [], emptyText = "暂无日志输出", onDownload }) {
  const toast = useToast();
  const [query, setQuery] = useState("");
  const [wrap, setWrap] = useState(true);

  const normalized = useMemo(
    () => (Array.isArray(lines) ? lines : String(lines || "").split("\n").filter(Boolean)),
    [lines],
  );
  const q = query.trim().toLowerCase();
  const hitCount = useMemo(
    () => (q ? normalized.filter((l) => String(l).toLowerCase().includes(q)).length : 0),
    [normalized, q],
  );

  async function copyAll() {
    try {
      await navigator.clipboard.writeText(normalized.join("\n"));
      toast.success("已复制全部日志");
    } catch {
      toast.error("复制失败");
    }
  }

  return (
    <div className="col fill" style={{ gap: 0 }}>
      <div className="log-bar">
        <div className="input sm" style={{ width: 220 }}>
          <Icon name="search" size={14} />
          <input
            value={query}
            placeholder="搜索日志关键字"
            aria-label="搜索日志关键字"
            onChange={(e) => setQuery(e.target.value)}
          />
          {q ? <span className="hint num">{hitCount} 处</span> : null}
        </div>
        <Switch checked={wrap} onChange={setWrap} label="自动换行" />
        <div style={{ marginLeft: "auto", display: "flex", gap: 4 }}>
          <IconButton icon="copy" label="复制日志" size="sm" onClick={copyAll} />
          {onDownload ? <IconButton icon="download" label="下载全部" size="sm" onClick={onDownload} /> : null}
        </div>
      </div>
      <div className={`code flush fill ${wrap ? "wrap" : ""}`.trim()}>
        {normalized.length === 0 ? (
          <div className="hint" style={{ padding: 24 }}>{emptyText}</div>
        ) : (
          normalized.map((line, i) => {
            const text = typeof line === "string" ? line : JSON.stringify(line);
            const low = text.toLowerCase();
            const isHit = q && low.includes(q);
            const tone = low.includes("error") || low.includes("fail") || low.includes("失败")
              ? "err"
              : low.includes("warn") || low.includes("告警")
                ? "warn"
                : "";
            return (
              <div key={i} className={`ln ${isHit ? "is-hit" : ""}`}>
                <span className="n num">{i + 1}</span>
                <span className={`c ${tone}`}>{text}</span>
              </div>
            );
          })
        )}
      </div>
    </div>
  );
}

export function OneTimeSecret({ title = "一次性凭证", secret, expiresAt, command, warning = "凭证只显示这一次，关闭后无法再次查看，丢失请撤销后重新签发。", onClose }) {
  const toast = useToast();
  if (!secret) return null;

  async function copy(text, label) {
    try {
      await navigator.clipboard.writeText(text);
      toast.success(`已复制${label}`);
    } catch {
      toast.error("复制失败");
    }
  }

  return (
    <div className="secret-box" role="region" aria-label={title}>
      <Alert tone="warning" title={title}>
        {warning}
        {expiresAt ? `（有效至 ${new Date(expiresAt).toLocaleString()}）` : ""}
      </Alert>
      <div className="secret-row">
        <code style={{ flex: 1, overflowWrap: "anywhere" }}>{secret}</code>
        <Button size="sm" icon="copy" onClick={() => copy(secret, "凭证")}>复制凭证</Button>
      </div>
      {command ? (
        <div>
          <div className="hint" style={{ marginBottom: 4 }}>目标机执行命令：</div>
          <div className="secret-row">
            <code style={{ flex: 1, overflowWrap: "anywhere" }}>{command}</code>
            <Button size="sm" icon="copy" onClick={() => copy(command, "命令")}>复制命令</Button>
          </div>
        </div>
      ) : null}
      {onClose ? (
        <div style={{ display: "flex", justifyContent: "flex-end" }}>
          <Button size="sm" onClick={onClose}>我已妥善保存，收起凭证</Button>
        </div>
      ) : null}
    </div>
  );
}
