// 模板编辑 › 部署步骤：左侧步骤列表，两张设计稿共用。window.BUILDER_SELECTED 决定选中哪一步。
(() => {
  const steps = [
    ["upload", "分发制品包", "文件分发", "从软件仓库分发 order-service-3.2.0.tar.gz", ""],
    ["terminal", "停止旧服务", "脚本执行", "stop-service.sh · 执行账号 appuser", ""],
    ["database", "初始化订单库表", "数据库脚本", "齐套文件 sql/order/V3.2.0__init.sql · 版本 3.2.0", ""],
    ["sliders", "更新运行配置", "更新配置", "从配置中心写入运行配置", "warn:未选择配置项"],
    ["terminal", "启动服务", "脚本执行", "start-service.sh · 执行账号 appuser", ""],
    ["link", "健康检查", "API 调用", "目标主机发起 GET /actuator/health", "off"],
  ];
  const sel = window.BUILDER_SELECTED ?? -1;
  document.write(`
  <style>
    .steps-col { padding: 20px 24px; overflow: auto; }
    .steps-col .inner { max-width: 640px; }
    .stepc { display: flex; align-items: center; gap: 12px; min-height: 68px; padding: 10px 12px 10px 8px; border: 1px solid var(--hi-color-border); border-radius: var(--hi-radius-lg); background: var(--hi-color-bg-container); cursor: pointer; }
    .stepc + .stepc, .stepc + .add-slot { margin-top: 8px; }
    .stepc:hover { border-color: var(--hi-color-border-strong); }
    .stepc.is-on { border-color: var(--hi-color-primary); box-shadow: inset 0 0 0 1px var(--hi-color-primary); }
    .stepc.is-off { background: var(--hi-color-fill-1); }
    .stepc.is-off .t, .stepc.is-off .d { color: var(--hi-color-text-tertiary); }
    .stepc .grip { color: var(--hi-color-neutral-icon); cursor: grab; }
    .stepc .no { width: 20px; text-align: center; color: var(--hi-color-text-tertiary); font-variant-numeric: tabular-nums; }
    .stepc .body { flex: 1; min-width: 0; }
    .stepc .t { display: flex; align-items: center; gap: 8px; font-weight: 600; }
    .stepc .t .type { font-weight: 400; color: var(--hi-color-text-tertiary); }
    .stepc .d { font-size: 12px; line-height: 20px; color: var(--hi-color-text-tertiary); }
    .stepc .err { display: inline-flex; align-items: center; gap: 4px; font-size: 12px; font-weight: 400; color: var(--hi-color-error); }
    .stepc .err svg.i { width: 14px; height: 14px; }
    .add-slot { display: flex; align-items: center; justify-content: center; gap: 8px; height: 56px; border: 1px dashed var(--hi-color-border-strong); border-radius: var(--hi-radius-lg); color: var(--hi-color-text-secondary); cursor: pointer; }
    .add-slot.is-on { border-color: var(--hi-color-primary); background: var(--hi-color-primary-bg); color: var(--hi-color-primary); }
  </style>
  <div class="pane fill steps-col"><div class="inner">
    ${steps.map(([ic, name, type, desc, flag], i) => `
      <div class="stepc ${i === sel ? "is-on" : ""} ${flag === "off" ? "is-off" : ""}">
        <i data-i="grip" class="grip"></i><span class="no">${i + 1}</span>
        <span class="tile"><i data-i="${ic}"></i></span>
        <div class="body">
          <div class="t">${name}<span class="type">${type}</span>${flag.startsWith("warn:") ? `<span class="err"><i data-i="warn"></i>${flag.slice(5)}</span>` : ""}${flag === "off" ? `<span class="tag">已禁用</span>` : ""}</div>
          <div class="d">${desc}</div>
        </div>
        <button class="btn icon" aria-label="更多操作"><i data-i="more"></i></button>
      </div>`).join("")}
    <div class="add-slot ${sel < 0 ? "is-on" : ""}"><i data-i="plus"></i>添加步骤</div>
  </div></div>`);
})();
