// 卡片、分栏卡片、对象面板、统计卡、描述列表与键值条（DESIGN.md 3.7 & 5.16）。
import React from "react";
import { Link } from "../lib/router";

export function PageCard({ fill = true, className = "", children }) {
  return (
    <section className={`card ${fill ? "fill" : "stack"} ${className}`.trim()}>
      {children}
    </section>
  );
}

export function SplitCard({ fill = true, className = "", children }) {
  return (
    <section className={`card split ${fill ? "fill" : ""} ${className}`.trim()}>
      {children}
    </section>
  );
}

export function CardHead({ title, extra, children }) {
  return (
    <div className="card-head">
      {title ? <h2 className="card-title">{title}</h2> : null}
      {children}
      {extra ? <div className="extra">{extra}</div> : null}
    </div>
  );
}

export function CardFoot({ className = "", children }) {
  return <div className={`card-foot ${className}`.trim()}>{children}</div>;
}

export function ObjectPanel({ title, badges, facts = [] }) {
  return (
    <div className="obj-head">
      <div className="name">{title || "—"}</div>
      {badges ? <div className="meta">{badges}</div> : null}
      {facts.length > 0 ? (
        <dl>
          {facts.map((f, idx) => (
            <React.Fragment key={f.label || idx}>
              <dt>{f.label}</dt>
              <dd className={f.mono ? "mono" : ""}>{f.value ?? "—"}</dd>
            </React.Fragment>
          ))}
        </dl>
      ) : null}
    </div>
  );
}

export function StatTile({ label, value, unit, sub, tone, to, onClick }) {
  const vCls = tone === "error" ? "v is-error" : tone === "warning" ? "v is-warning" : "v";
  const content = (
    <>
      <div className="k">{label}</div>
      <div className={vCls}>
        {value ?? 0}
        {unit ? <small>{unit}</small> : null}
      </div>
      {sub ? <div className="s">{sub}</div> : null}
    </>
  );
  if (to) {
    return <Link to={to} className="card stat">{content}</Link>;
  }
  if (onClick) {
    return <button type="button" className="card stat" onClick={onClick}>{content}</button>;
  }
  return <div className="card stat">{content}</div>;
}

export function Descriptions({ items = [], cols = 4 }) {
  const cls = cols === 2 ? "desc cols-2" : cols === 3 ? "desc cols-3" : "desc";
  return (
    <dl className={cls}>
      {items.map((item, idx) => (
        <div key={item.label || idx}>
          <dt>{item.label}</dt>
          <dd className={item.mono ? "mono" : ""}>
            {item.value === null || item.value === undefined || item.value === "" ? "—" : item.value}
          </dd>
        </div>
      ))}
    </dl>
  );
}

export function KeyValueStrip({ items = [] }) {
  return (
    <dl className="kv">
      {items.slice(0, 4).map((item, idx) => (
        <div key={item.label || idx} title={`${item.label}：${item.title || item.value || "—"}`}>
          <dt>{item.label}：</dt>
          <dd className={item.mono ? "mono" : ""}>{item.value ?? "—"}</dd>
        </div>
      ))}
    </dl>
  );
}
