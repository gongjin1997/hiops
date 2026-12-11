// 工具栏、搜索框、页签、分段控制器与横向步骤条（DESIGN.md 5.9, 5.11, 5.12）。
import React from "react";
import { Icon, Button, IconButton } from "./Button";
import { formatClock } from "../lib/format";

export function SearchInput({ value, onChange, placeholder = "搜索", width = 220, onEnter }) {
  return (
    <div className="input" style={{ width }}>
      <Icon name="search" size={16} />
      <input
        type="search"
        value={value}
        placeholder={placeholder}
        aria-label={placeholder}
        onChange={(e) => onChange(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Enter" && onEnter) onEnter();
        }}
      />
    </div>
  );
}

export function FilterSelect({ value, onChange, options = [], label = "筛选", width = 152 }) {
  return (
    <div className="select" style={{ width }}>
      <select aria-label={label} value={value} onChange={(e) => onChange(e.target.value)}>
        {options.map((opt) => (
          <option key={opt.value} value={opt.value}>{opt.label}</option>
        ))}
      </select>
    </div>
  );
}

export function Toolbar({ left, right, updatedAt, onRefresh, refreshing = false, onReset, hasFilter = false }) {
  return (
    <div className="toolbar">
      {left}
      {hasFilter && onReset ? (
        <Button variant="link" onClick={onReset}>重置</Button>
      ) : null}
      <div className="right">
        {updatedAt ? <span className="hint num">更新于 {formatClock(updatedAt)}</span> : null}
        {onRefresh ? (
          <IconButton
            icon="refresh"
            label="刷新"
            onClick={onRefresh}
            disabled={refreshing}
          />
        ) : null}
        {right ? (
          <>
            {(updatedAt || onRefresh) ? <span className="vsep" aria-hidden="true" /> : null}
            {right}
          </>
        ) : null}
      </div>
    </div>
  );
}

export function Tabs({ items = [], activeKey, onChange, extra }) {
  return (
    <div className="tabs" role="tablist">
      {items.map((item) => {
        const active = item.key === activeKey;
        return (
          <button
            key={item.key}
            type="button"
            role="tab"
            aria-selected={active}
            className={`tab ${active ? "is-on" : ""}`}
            onClick={() => onChange(item.key)}
          >
            {item.label}
            {item.count !== undefined && item.count !== null ? <span className="n">{item.count}</span> : null}
          </button>
        );
      })}
      {extra ? <div className="extra">{extra}</div> : null}
    </div>
  );
}

export function Segmented({ options = [], value, onChange }) {
  return (
    <div className="segmented" role="radiogroup">
      {options.map((opt) => {
        const on = opt.value === value;
        return (
          <button
            key={opt.value}
            type="button"
            role="radio"
            aria-checked={on}
            className={`seg ${on ? "is-on" : ""}`}
            onClick={() => onChange(opt.value)}
          >
            {opt.label}
          </button>
        );
      })}
    </div>
  );
}

export function Steps({ items = [], current = 0 }) {
  return (
    <div className="steps" aria-label="步骤进度">
      {items.map((item, idx) => {
        const state = idx < current ? "is-done" : idx === current ? "is-on" : "";
        return (
          <React.Fragment key={item.key || item.title || idx}>
            {idx > 0 ? <span className="line" aria-hidden="true" /> : null}
            <div className={`step ${state}`}>
              <span className="no num">{idx < current ? "✓" : idx + 1}</span>
              <span>{item.title}</span>
            </div>
          </React.Fragment>
        );
      })}
    </div>
  );
}
