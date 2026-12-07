// 设计稿辅助脚本：注入图标，按 <body data-nav data-env data-env-name> 生成统一外壳。
(() => {
  const P = {
    menu: "M4 6h16M4 12h16M4 18h16",
    search: "M11 4a7 7 0 1 0 0 14 7 7 0 0 0 0-14zM20 20l-4-4",
    "chev-down": "M6 9l6 6 6-6", "chev-right": "M9 6l6 6-6 6", "chev-left": "M15 6l-6 6 6 6",
    plus: "M12 5v14M5 12h14",
    refresh: "M20 11a8 8 0 1 0-2.3 5.7M20 5v6h-6",
    settings: "M12.22 2h-.44a2 2 0 0 0-2 2v.18a2 2 0 0 1-1 1.73l-.43.25a2 2 0 0 1-2 0l-.15-.08a2 2 0 0 0-2.73.73l-.22.38a2 2 0 0 0 .73 2.73l.15.1a2 2 0 0 1 1 1.72v.51a2 2 0 0 1-1 1.74l-.15.09a2 2 0 0 0-.73 2.73l.22.38a2 2 0 0 0 2.73.73l.15-.08a2 2 0 0 1 2 0l.43.25a2 2 0 0 1 1 1.73V20a2 2 0 0 0 2 2h.44a2 2 0 0 0 2-2v-.18a2 2 0 0 1 1-1.73l.43-.25a2 2 0 0 1 2 0l.15.08a2 2 0 0 0 2.73-.73l.22-.39a2 2 0 0 0-.73-2.73l-.15-.08a2 2 0 0 1-1-1.74v-.5a2 2 0 0 1 1-1.74l.15-.09a2 2 0 0 0 .73-2.73l-.22-.38a2 2 0 0 0-2.73-.73l-.15.08a2 2 0 0 1-2 0l-.43-.25a2 2 0 0 1-1-1.73V4a2 2 0 0 0-2-2zM12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6z",
    home: "M3 11l9-8 9 8M5 10v10h14V10M10 20v-6h4v6",
    box: "M21 8l-9-5-9 5v8l9 5 9-5V8zM3 8l9 5 9-5M12 13v8",
    layers: "M12 3l9 5-9 5-9-5 9-5zM3 13l9 5 9-5M3 17l9 5 9-5",
    server: "M5 4h14a2 2 0 0 1 2 2v3a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2zM5 13h14a2 2 0 0 1 2 2v3a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-3a2 2 0 0 1 2-2zM7 7.5h.01M7 16.5h.01",
    sliders: "M4 6h9M17 6h3M4 12h3M11 12h9M4 18h11M19 18h1M15 4v4M9 10v4M17 16v4",
    terminal: "M5 4h14a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2zM7 9l3 3-3 3M13 15h4",
    link: "M9 7H7a5 5 0 0 0 0 10h2M15 7h2a5 5 0 0 1 0 10h-2M8 12h8",
    shield: "M12 3l8 3v6c0 4.5-3.4 8-8 9-4.6-1-8-4.5-8-9V6l8-3zM9 12l2 2 4-4",
    user: "M12 4a4 4 0 1 0 0 8 4 4 0 0 0 0-8zM4 20c0-4 4-6 8-6s8 2 8 6",
    more: "M5 12h.01M12 12h.01M19 12h.01",
    close: "M6 6l12 12M18 6L6 18",
    check: "M5 12l5 5 9-10",
    "check-circle": "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM8 12l3 3 5-6",
    "x-circle": "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM9 9l6 6M15 9l-6 6",
    warn: "M12 4l9 16H3l9-16zM12 10v4M12 17h.01",
    info: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM12 11v5M12 8h.01",
    clock: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM12 7v5l3 2",
    copy: "M11 9h7a2 2 0 0 1 2 2v7a2 2 0 0 1-2 2h-7a2 2 0 0 1-2-2v-7a2 2 0 0 1 2-2zM5 15V6a2 2 0 0 1 2-2h9",
    folder: "M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z",
    file: "M6 3h8l4 4v14H6V3zM14 3v4h4",
    download: "M12 4v11M7 11l5 5 5-5M5 20h14",
    upload: "M12 20V9M7 13l5-5 5 5M5 4h14",
    columns: "M5 4h14a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2zM9 4v16M15 4v16",
    help: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM9.5 9.5a2.5 2.5 0 1 1 3.5 2.3c-.7.4-1 1-1 1.7M12 17h.01",
    pause: "M9 5v14M15 5v14",
    play: "M7 5l12 7-12 7V5z",
    circle: "M12 4a8 8 0 1 0 0 16 8 8 0 0 0 0-16z",
    inbox: "M3 13l3-8h12l3 8v6H3v-6zM3 13h5l1 3h6l1-3h5",
    edit: "M4 20h4L19 9l-4-4L4 16v4z",
    eye: "M2 12s4-7 10-7 10 7 10 7-4 7-10 7S2 12 2 12zM12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6z",
    lock: "M7 11h10a2 2 0 0 1 2 2v5a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2v-5a2 2 0 0 1 2-2zM8 11V8a4 4 0 0 1 8 0v3",
    expand: "M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5",
    calendar: "M5 5h14a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2zM3 10h18M8 3v4M16 3v4",
    sort: "M8 9l4-4 4 4M8 15l4 4 4-4",
    density: "M4 6h16M4 10h16M4 14h16M4 18h16",
    grip: "M9 6h.01M15 6h.01M9 12h.01M15 12h.01M9 18h.01M15 18h.01",
    code: "M8 8l-4 4 4 4M16 8l4 4-4 4M13 6l-2 12",
    trash: "M5 7h14M9 7V4h6v3M7 7l1 13h8l1-13",
    users: "M9 5a3 3 0 1 0 0 6 3 3 0 0 0 0-6zM3 19c0-3.3 2.7-5 6-5s6 1.7 6 5M16 5.2a3 3 0 0 1 0 5.6M18 14.3c1.8.6 3 2 3 4.7",
    stop: "M7 7h10v10H7z",
    filter: "M4 5h16l-6 8v5l-4 2v-7L4 5z",
    "arrow-down": "M12 5v14M6 13l6 6 6-6",
    enter: "M19 6v7H6M10 9l-4 4 4 4",
    minus: "M5 12h14",
    approve: "M9 11l3 3 8-8M20 12v6a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h9",
    rocket: "M5 15c-1.5 1.5-2 5-2 5s3.5-.5 5-2M9 15l-3-3c1-3 3.5-7 9-8 0 0 1 5.5-8 11zM14 9a1 1 0 1 0 0-.01M12 12l-2 7 3-2M11 10l-7 2 2 3",
    database: "M12 3c4.4 0 8 1.3 8 3s-3.6 3-8 3-8-1.3-8-3 3.6-3 8-3zM4 6v12c0 1.7 3.6 3 8 3s8-1.3 8-3V6M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3",
    users2: "M16 11a3 3 0 1 0 0-6M9 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM2 21c0-3.5 3-6 7-6s7 2.5 7 6M17 15c2.8.3 5 2.5 5 6",
    filecopy: "M8 8h10a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2V10a2 2 0 0 1 2-2zM4 16V4a2 2 0 0 1 2-2h10",
    flow: "M6 3v6M6 15v6M18 3v18M6 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6zM6 12h6a6 6 0 0 0 6-6",
    globe: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM3 12h18M12 3c2.5 2.7 3.8 5.7 3.8 9s-1.3 6.3-3.8 9c-2.5-2.7-3.8-5.7-3.8-9S9.5 5.7 12 3z",
    activity: "M3 12h4l3-8 4 16 3-8h4",
    history: "M3 12a9 9 0 1 0 3-6.7M3 4v5h5M12 8v4l3 2",
  };
  const heavy = new Set(["more", "grip"]);
  const icon = (name, cls = "", style = "") => `<svg class="i ${cls}"${style || heavy.has(name) ? ` style="${heavy.has(name) ? "stroke-width:2.6;" : ""}${style}"` : ""} viewBox="0 0 24 24" aria-hidden="true"><path d="${P[name] || P.circle}"/></svg>`;
  window.hiIcon = icon;
  const hydrate = root => root.querySelectorAll("i[data-i]").forEach(el => { el.outerHTML = icon(el.dataset.i, el.className, el.getAttribute("style") || ""); });

  const nav = [
    ["home", "运维总览", "home"],
    ["approvals", "审批中心", "approve", null, 4],
    ["delivery", "交付管理", "box", [["projects", "交付工程"], ["params", "工程参数"], ["artifact-rules", "制品规则"], ["service-catalog", "服务目录"]]],
    ["release", "发布管理", "rocket", [["releases", "发布记录"], ["changes", "变更管理"], ["workflows", "编排流程"], ["schedules", "定时任务"]]],
    ["apps", "应用部署", "layers", [["templates", "部署模板"], ["components", "组件模板"], ["stacks", "部署堆栈"]]],
    ["assets", "资产管理", "server", [["hosts", "主机资产"], ["nodes", "执行节点"], ["topology", "业务拓扑"], ["processes", "进程管理"], ["groups", "动态分组"], ["models", "资产模型"]]],
    ["config", "配置管理", "sliders", [["items", "配置中心"], ["files", "配置文件"], ["master-data", "基础数据"], ["dictionary", "数据字典"]]],
    ["ops", "运维作业", "terminal", [["dispatch", "文件分发"], ["collect", "文件收集"], ["commands", "命令执行"], ["runs", "执行记录"], ["scripts", "脚本仓库"], ["packages", "软件仓库"], ["accounts", "执行账号"]]],
    ["api", "接口管理", "link", [["apis", "接口列表"], ["routes", "接口路由"], ["calls", "调用记录"]]],
    ["monitor", "监控告警", "activity", [["alerts", "告警事件"], ["metrics", "运行指标"], ["checks", "服务检查"]]],
    ["audit", "审计日志", "shield"],
    "-",
    ["admin", "系统管理", "settings", [["environments", "环境管理"], ["users", "用户管理"], ["roles", "角色权限"], ["tokens", "访问令牌"], ["navigation", "菜单管理"], ["integrations", "集成配置"], ["operation-log", "操作日志"], ["upgrade", "平台升级"]]],
  ];
  const envTag = { production: ["error", "生产"], staging: ["warning", "预发布"], development: ["success", "开发"], custom: ["", "自定义"] };

  const body = document.body;
  if (body.dataset.nav !== undefined) {
    const [group, leaf] = body.dataset.nav.split("/");
    const env = body.dataset.env || "production";
    const envName = body.dataset.envName || "华东生产";
    const logo = `<svg viewBox="0 0 40 26" aria-hidden="true"><path fill="#1890ff" transform="translate(1 1)" d="M28.752,24V0h8.239A1.015,1.015,0,0,1,38,1.021V22.979A1.015,1.015,0,0,1,36.991,24ZM11.939,24V14.127a.676.676,0,0,1,.672-.68H25.389a.677.677,0,0,1,.673.68V24ZM1.009,24A1.015,1.015,0,0,1,0,22.979V1.021A1.015,1.015,0,0,1,1.009,0H9.248V24Zm11.6-13.447a.677.677,0,0,1-.672-.681V0H26.062V9.872a.677.677,0,0,1-.673.681Z"/></svg>`;
    const parts = (body.dataset.crumb || "").split("/").map(t => t.trim()).filter(Boolean);
    const crumb = parts.length ? `<nav class="shell-crumb" aria-label="当前位置">${parts.map((t, i) => i === parts.length - 1 ? `<h1 class="current">${t}</h1>` : `<a href="#">${t}</a><span class="sep">/</span>`).join("")}</nav>` : "";
    // 平台级页面（系统管理、个人账号）不属于任何环境：切换器显示“全局”，不画生产红线
    const platform = group === "admin" || group === "account";
    const open = body.dataset.envOpen !== undefined ? "is-open" : "";
    const envButton = platform
      ? `<button class="env-switch is-global ${open}" title="系统管理不区分环境">${icon("globe")}<span class="name">全局</span>${icon("chev-down")}</button>`
      : `<button class="env-switch ${open}"><span class="tag ${envTag[env][0]}">${envTag[env][1]}</span><span class="name">${envName}</span>${icon("chev-down")}</button>`;
    const header = `<header class="shell-header ${env === "production" && !platform ? "is-production" : ""}">
      <div class="shell-brand"><button class="btn icon" aria-label="折叠导航">${icon("menu", "lg")}</button><a class="shell-logo" href="#">${logo}<span>运维平台</span></a></div>
      ${crumb}
      <div class="shell-search">${icon("search")}<span>搜索</span><kbd>Ctrl K</kbd></div>
      ${envButton}
      <div class="shell-tools"><button class="btn icon" aria-label="帮助">${icon("help", "lg")}</button><span class="account"><span class="avatar">李</span><span>李工</span>${icon("chev-down")}</span></div>
    </header>`;
    const side = nav.map(item => {
      if (item === "-") return `<div class="nav-divider"></div>`;
      const [key, label, ic, children, count] = item;
      if (!children) return `<a class="nav-item ${group === key ? "is-active" : ""}">${icon(ic)}<span>${label}</span>${count ? `<span class="nav-count" aria-label="${count} 项待处理">${count}</span>` : ""}</a>`;
      const open = group === key;
      return `<div class="nav-group ${open ? "is-open" : ""}"><a class="nav-item">${icon(ic)}<span>${label}</span>${icon("chev-right", "chev")}</a><div class="nav-sub">${children.map(([k, l]) => `<a class="nav-item ${open && leaf === k ? "is-active" : ""}">${l}</a>`).join("")}</div></div>`;
    }).join("");
    const main = document.createElement("main");
    main.className = "shell-main";
    main.append(...body.childNodes);
    body.innerHTML = header + `<nav class="shell-sidebar" aria-label="主导航">${side}</nav>`;
    body.append(main);
    // 弹层挂在 body 下，盖住页头和侧栏
    main.querySelectorAll(":scope > .mask, :scope > .modal, :scope > .drawer, :scope > .popup").forEach(el => body.append(el));
  }
  hydrate(document);
})();
