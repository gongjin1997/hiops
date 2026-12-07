// Shared header used by the published LiveOps business modules.
(() => {
  const api = "/liveops/api/v1";
  const home = "/liveops/#/platform";
  const settings = "/liveops/systemcfg/";
  const appDeploy = "/liveops/appdeploy/";
  const deliverPage = "/liveops/deployDelivers/";
  const orderPage = "/liveops/resource-orders/";
  const header = document.getElementById("hic_Header");
  if (!header || header.dataset.liveopsNav === "ready") return;
  header.dataset.liveopsNav = "ready";
  document.body.dataset.liveopsModule = location.pathname.split("/")[2] || "portal";
  header.className = "liveops-navigation";
  header.setAttribute("aria-label", "LiveOps 主导航");

  if (["/liveops/nodemanage/", "/liveops/nodemanage/index.html"].includes(location.pathname)) {
    const followPluginBookmark = () => {
      const alias = /^#\/nodemanage\/plug\/?(\?.*)?$/.exec(location.hash);
      if (alias) location.replace("#/nodemanage/pluginModel" + (alias[1] || ""));
    };
    followPluginBookmark();
    window.addEventListener("hashchange", followPluginBookmark);
  }

  if (!document.querySelector('link[data-liveops-navigation]')) {
    const style = document.createElement("link");
    style.rel = "stylesheet";
    style.href = "/liveops/navigation.css";
    style.dataset.liveopsNavigation = "";
    document.head.append(style);
  }

  function el(tag, text, cls) {
    const n = document.createElement(tag);
    if (text !== undefined) n.textContent = text;
    if (cls) n.className = cls;
    return n;
  }
  function link(label, href) {
    const a = el("a", label);
    a.href = href;
    return a;
  }
  function button(label, onClick) {
    const b = el("button", label);
    b.type = "button";
    b.addEventListener("click", onClick);
    return b;
  }
  function menu(label, cls, compactLabel) {
    const d = el("details", undefined, cls);
    const trigger = el("summary");
    const title = el("span", label, "liveops-menu-label");
    trigger.append(title);
    if (compactLabel) {
      const compact = el("span", compactLabel, "liveops-compact-label");
      compact.setAttribute("aria-hidden", "true");
      trigger.append(compact);
      trigger.setAttribute("aria-label", label);
    }
    const panel = el("div", undefined, "liveops-menu-panel");
    d.append(trigger, panel);
    header.append(d);
    d.addEventListener("toggle", () => {
      if (d.open) for (const other of header.querySelectorAll("details[open]")) if (other !== d) other.open = false;
    });
    return {root:d, trigger, panel, title};
  }
  function closeMenus() { for (const d of header.querySelectorAll("details[open]")) d.open = false; }
  header.addEventListener("keydown", e => {
    if (e.key === "Escape") {
      const open = header.querySelector("details[open]");
      if (open) { open.open = false; open.querySelector("summary").focus(); }
    }
  });
  document.addEventListener("pointerdown", e => { if (!header.contains(e.target)) closeMenus(); });
  header.addEventListener("focusout", e => { if (e.relatedTarget && !header.contains(e.relatedTarget)) closeMenus(); });
  window.addEventListener("hashchange", closeMenus);

  const logo = link("",home);
  logo.className = "liveops-home";
  logo.setAttribute("aria-label","LiveOps 首页");
  const img = el("img");
  img.src = "/liveops/common/header/images/HORIZ_icon.svg"; img.alt = ""; img.width = 40; img.height = 26; logo.append(img);
  header.replaceChildren(logo);
  // The same module tree opens from a button on narrow screens.
  const sidebar = () => document.querySelector("#hic_MainPanel .ant-layout-sider");
  const narrow = matchMedia("(max-width: 1024px)");
  const backdrop = el("div", undefined, "liveops-module-backdrop");
  backdrop.setAttribute("aria-hidden", "true");
  document.body.append(backdrop);
  const drawerButton = button("栏目", () => {
    const target = sidebar();
    if(!target) return;
    closeMenus();
    const open = document.body.classList.toggle("liveops-sider-open");
    drawerButton.setAttribute("aria-expanded", String(open));
    if (open) {
      if (!target.id) target.id = "liveops-module-sidebar";
      drawerButton.setAttribute("aria-controls", target.id);
      const first = target.querySelector(".ant-menu-item-selected, [role='menuitem'], [role='button']");
      if (first) first.focus();
    }
  });
  drawerButton.className="liveops-module-trigger";
  drawerButton.setAttribute("aria-label","模块栏目");
  drawerButton.setAttribute("aria-expanded","false");
  header.append(drawerButton);
  function closeDrawer(focus=false) {
    if(!document.body.classList.contains("liveops-sider-open"))return;
    document.body.classList.remove("liveops-sider-open");drawerButton.setAttribute("aria-expanded","false");
    if(focus)drawerButton.focus();
  }
  document.addEventListener("click", e=>{
    if(!e.target.closest)return;
    if(e.target.closest(".ant-layout-sider .ant-menu-item") || (!e.target.closest(".ant-layout-sider") && e.target!==drawerButton))closeDrawer();
  });
  document.addEventListener("keydown",e=>{if(e.key==="Escape")closeDrawer(true)});
  window.addEventListener("hashchange", () => closeDrawer());
  narrow.addEventListener("change", () => closeDrawer());
  const environment = menu("选择环境","liveops-environment");
  environment.trigger.id = "headerApplyName";
  environment.trigger.setAttribute("aria-label","选择环境");
  const services = menu("服务菜单","liveops-services");
  const user = menu("个人账号", "liveops-user", "账号");
  user.trigger.id = "a_name";
  const language = menu(document.cookie.includes("lang=en_US") ? "English" : "简体中文", "liveops-language", "语言");
  const message = el("span", undefined,"liveops-nav-status");
  message.setAttribute("role","status");
  header.append(message);
  async function request(url, method = "GET", data) {
    const response = await fetch(url,{method,credentials:"same-origin",headers:data?{"Content-Type":"application/json"}:undefined,body:data?JSON.stringify(data):undefined});
    if (response.status === 401) { location.replace("/liveops/login?returnTo="+encodeURIComponent(location.pathname+location.search+location.hash));throw Error("请重新登录"); }
    const body = await response.json();
    if (!response.ok) throw Error(body.error || "操作失败");
    return body;
  }
  function report(e) { message.textContent = e.message; }
  function chooseLanguage(value) {
    document.cookie = "lang="+(value === "zh-CN" ? "zh_CN" : "en_US")+";Path=/;SameSite=Lax";
    document.cookie = "_ROMA_LANG="+value+";Path=/;SameSite=Lax";
    if(typeof window.hicHelper?.changeLang === "function") window.hicHelper.changeLang(value);
    else location.reload();
  }
  language.panel.append(button("简体中文",()=>chooseLanguage("zh-CN")),button("English",()=>chooseLanguage("en-US")));
  user.panel.append(link("个人账号","/liveops/account"));
  const logout = button("退出登录",async()=>{
    try { await request(api+"/logout","POST"); location.replace("/liveops/login"); } catch(e) { report(e); }
  });
  logout.id = "a_logout";
  user.panel.append(logout);

  let directoryState = { status: "正在读取栏目…", groups: [] };
  function showDirectory(state) {
    directoryState = state;
    document.querySelectorAll("liveops-directory").forEach(view => view.update());
  }
  function serviceURL(raw) {
    if (!raw) return null;
    try {
      const url = new URL(raw, location.origin + "/liveops/");
      return url.origin === location.origin && !url.username && !url.password && url.pathname.startsWith("/liveops/") ? url : null;
    } catch { return null; }
  }

  function serviceGroups(items, actor, active) {
    const groups = [];
    for (const item of items) {
      const module = serviceURL(item.url);
      if (!item.enabled || !module) continue;
      const entries = [];
      const seen = new Set();
      function children(nodes, parents) {
        for (const node of nodes || []) {
          if (!node.enabled || !node.name) continue;
          if (node.children?.length) {
            children(node.children, parents.concat(node.name));
            continue;
          }
          if (!node.url) continue;
          let href;
          let name = node.name;
          if (node.url.startsWith("/") && !node.url.startsWith("//") && !node.url.startsWith("/liveops/")) {
            const route = new URL(module.pathname, location.origin);
            route.hash = node.url;
            href = route;
          } else href = serviceURL(node.url);
          if (!href) continue;
          if (href.pathname === settings) {
            if (!actor.isAdmin && ["#/admin/sysLog","#/admin/column","#/admin/user"].includes(href.hash)) continue;
            const permissionLabels = {
              "#/admin/role": "权限组",
              "#/admin/perm": "权限项",
              "#/admin/appPerm": "环境来源",
              "#/systemcfg/authManager": "环境权限",
            };
            const [hash, search] = href.hash.split("?");
            const section = hash.replace(/\/$/, "");
            const label = permissionLabels[section];
            if (active && section === "#/admin/timedtask" && !href.searchParams.has("viewEnvironment")) {
              href.searchParams.set("viewEnvironment", active.id);
            }
            if (label) {
              name = label;
              const bookmarkScope = new URLSearchParams(search).get("environment");
              if (active && !href.searchParams.has("environment") && bookmarkScope === null) {
                href.searchParams.set("environment", active.id);
              }
            }
          }
          const path = href.pathname + href.search + href.hash;
          if (seen.has(path)) continue;
          seen.add(path);
          entries.push({name, path, parents});
        }
      }
      children(item.children, []);
      const modulePath = module.pathname.replace(/\/index\.html$/, "/").replace(/\/?$/, "/");
      if (active && modulePath === appDeploy) {
        const scope = new URLSearchParams({viewEnvironment: active.id});
        entries.push({name:"CSB 资源订购", path:orderPage + "?" + scope, parents:[]});
        entries.push({name:"组件与模型版本", path:settings + "?" + scope + "#/systemcfg/componentTemplates", parents:[]});
      }
      if (active && modulePath === deliverPage) {
        const scope = new URLSearchParams({viewEnvironment: active.id});
        entries.push({name:"部署规格历史与切换", path:settings + "?" + scope + "#/systemcfg/specHistory", parents:[]});
      }
      groups.push({name:item.name, path:module.pathname+module.search+module.hash, entries});
    }
    return groups;
  }

  class ServiceDirectory extends HTMLElement {
    connectedCallback() {
      if (this.search) { this.update(); return; }
      const heading = el("h2","业务导航");
      this.search = el("input");
      this.search.type = "search";
      this.search.placeholder = "搜索业务或栏目";
      this.search.setAttribute("aria-label","搜索业务或栏目");
      this.result = el("nav",undefined,"liveops-directory-results");
      this.result.setAttribute("aria-label","业务栏目");
      this.status = el("p",undefined,"liveops-directory-status");
      this.status.setAttribute("role","status");
      this.search.addEventListener("input",() => this.update());
      this.append(heading,this.search,this.status,this.result);
      this.update();
    }
    update() {
      if (!this.search) return;
      const term = this.search.value.trim().toLocaleLowerCase();
      const lastOpened = new Set([...this.result.querySelectorAll("details[open]")].map(row => row.dataset.module));
      const sections = [];
      for (const group of directoryState.groups) {
        const entries = group.entries.filter(entry => [group.name,...entry.parents,entry.name].join(" ").toLocaleLowerCase().includes(term));
        if (term && !entries.length && !group.name.toLocaleLowerCase().includes(term)) continue;
        if (!entries.length) { sections.push(link(group.name,group.path)); continue; }
        const details = el("details");
        details.dataset.module = group.path;
        details.open = !!term || lastOpened.has(group.path);
        details.append(el("summary",group.name));
        const list = el("ul");
        for (const entry of entries) {
          const li = el("li");
          const to = link(entry.name,entry.path);
          if (entry.parents.length) to.append(el("small",entry.parents.join(" / ")));
          li.append(to);
          list.append(li);
        }
        details.append(list);
        sections.push(details);
      }
      this.status.textContent = directoryState.status || (!sections.length ? (term ? "没有匹配的栏目" : "当前环境暂无可见栏目") : "");
      this.result.replaceChildren(...sections);
    }
  }
  customElements.define("liveops-directory",ServiceDirectory);

  async function init() {
    const [actor, environments] = await Promise.all([request(api+"/session"),request(api+"/environments")]);
    const actorName = actor.name || actor.username;
    user.title.textContent = actorName;
    user.trigger.setAttribute("aria-label", actorName);
    user.trigger.title = actorName;
    const pageEnvironment = document.documentElement.dataset.liveopsEnvironment;
    const active = pageEnvironment ? environments.find(e => e.id === pageEnvironment) : environments.find(e => e.selected);
    environment.title.textContent = active ? active.name : pageEnvironment ? "此环境已不可访问" : "暂无授权环境";
    environment.trigger.title = environment.title.textContent;
    for (const env of environments) {
      const choice = button(env.name, async () => {
        choice.disabled = true;
        try {
          await request(api + "/session/environment", "POST", {environmentId:env.id});
          if (env.id === active?.id) {
            closeMenus();
            return;
          }
          const target = new URL(home, location.origin);
          target.searchParams.set("viewEnvironment", env.id);
          location.assign(target);
        } catch (error) { report(error); }
        finally { choice.disabled = false; }
      });
      choice.dataset.envId = env.id;
      if (env.id === active?.id) choice.setAttribute("aria-current", "true");
      environment.panel.append(choice);
    }
    if (active) {
      const helper = window.hicHelper;
      const appId = active.appId || active.id;
      if (helper) {
        const item = { id:active.id,appid:appId,project_id:appId,name:active.name,name_cn:active.name,name_en:active.name };
        helper.appId = appId;helper.appList = [item];
        helper.projectConfig?.onProjectInit?.(item,[item]);
        helper.onAppInit?.(item,[item],[item]);
      }
      const menu = await request("/liveops/system/api/menu/root","POST",{});

      if (menu.status !== "0000") throw Error("栏目读取失败，请刷新重试");
      const groups = serviceGroups(menu.listDto || [], actor, active);
      showDirectory({groups,status:""});
      for (const group of groups) services.panel.append(link(group.name,group.path));
      const currentModulePath = location.pathname.replace(/\/index\.html$/, "/");
      if ([appDeploy, orderPage].includes(currentModulePath)) {
        const allEntries = groups.flatMap(group => group.entries);
        const orderLink = allEntries.find(item => item.path.startsWith(orderPage + "?"));
        if (orderLink) services.panel.append(link(orderLink.name, orderLink.path));
        const compLink = allEntries.find(item => item.path.includes("#/systemcfg/componentTemplates"));
        if (compLink) services.panel.append(link(compLink.name, compLink.path));
      }
      if (currentModulePath === deliverPage) {
        const specLink = groups.flatMap(group => group.entries).find(item => item.path.includes("#/systemcfg/specHistory"));
        if (specLink) services.panel.append(link(specLink.name, specLink.path));
      }
    }
    if (actor.isAdmin || environments.some(e=>e.role==="admin")) {
      environment.panel.append(link("环境设置",settings+"#/systemcfg/environments"));
      environment.panel.append(link("集成与存储配置",settings+"#/systemcfg/integrations"));
      if(!services.panel.querySelector('a[href="/liveops/systemcfg/"]')) services.panel.append(link("系统管理",settings));
      user.panel.prepend(link("系统管理",settings));
    }
  }
  init().catch(error => { report(error); showDirectory({groups:[],status:error.message}); });
})();
