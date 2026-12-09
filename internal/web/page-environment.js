// Bind released business clients to the environment of the current document.
(() => {
  const environment = document.currentScript.dataset.environment;
  const parameter = "viewEnvironment";
  const header = "X-LiveOps-Environment";
  if (!environment) return;

  const routes = /* businesspage/routes.json */ null;
  const documents = new Set(routes.documents);
  const settings = "/liveops/systemcfg/";
  const managedSettings = new Set(routes.managedSettings);

  function localURL(input) {
    try {
      const url = new URL(input, document.baseURI);
      return url.origin === location.origin && !url.username && !url.password ? url : null;
    } catch {
      return null;
    }
  }

  function businessAPI(url) {
    return url && /^\/liveops(?:-dev)?\/(?:agent-platform|cmdb|config|foundation|model|opsAppDeploy|opsFile|opsSalt|runtime|system)\//.test(url.pathname);
  }

  function businessTarget(input) {
    const url = localURL(input);
    if (!url) return null;
    const path = url.pathname.replace(/\/index\.html$/, "/").replace(/\/?$/, "/");
    const section = url.hash.slice(1).split("?")[0].replace(/\/$/, "") || "/";
    if (path === settings && managedSettings.has(section)) return null;
    return documents.has(path) || businessAPI(url) ? url : null;
  }

  function scopedNavigation(input) {
    const url = businessTarget(input);
    if (!url || url.searchParams.has(parameter)) return null;
    url.searchParams.set(parameter, environment);
    return url;
  }

  function requestEnvironment(url) {
    return url.searchParams.get(parameter) ?? environment;
  }

  function scopeLink(element) {
    if (!element?.matches?.("a[href]")) return;
    const href = element.getAttribute("href");
    // Hash-only links use the already scoped URL and support the SPA router.
    if (!href || href.startsWith("#")) return;
    const scoped = scopedNavigation(href);
    if (scoped) element.setAttribute("href", scoped.pathname + scoped.search + scoped.hash);
  }

  function bindLinks() {
    for (const link of document.querySelectorAll("a[href]")) scopeLink(link);
    // Rendered links must carry the scope even when copied from the browser's
    // context menu or opened without a referrer.
    new MutationObserver(records => {
      for (const record of records) {
        if (record.type === "attributes") scopeLink(record.target);
        for (const node of record.addedNodes) {
          scopeLink(node);
          node.querySelectorAll?.("a[href]").forEach(scopeLink);
        }
      }
    }).observe(document.documentElement, {childList:true, subtree:true, attributes:true, attributeFilter:["href"]});
    for (const event of ["click", "auxclick", "contextmenu"]) {
      document.addEventListener(event, e => scopeLink(e.target.closest?.("a[href]")), true);
    }
  }

  function bindForms() {
    function scopeForm(form, submitter) {
      const override = submitter?.hasAttribute("formaction");
      const action = override ? submitter.formAction : form.action;
      const url = businessTarget(action);
      if (!url) return;
      // The browser replaces a GET action's query with successful form fields.
      // Serialize the scope with those fields, including an explicit action scope.
      const method = (submitter?.getAttribute("formmethod") || form.method).toLowerCase();
      if (method === "get") {
        const withEnvironment = event => {
          if (!event.formData.has(parameter)) {
            const scopes = url.searchParams.getAll(parameter);
            for (const value of scopes.length ? scopes : [environment]) event.formData.append(parameter, value);
          }
        };
        form.addEventListener("formdata", withEnvironment, {once:true});
        setTimeout(() => form.removeEventListener("formdata", withEnvironment), 0);
      } else if (method === "post" && !url.searchParams.has(parameter)) {
        url.searchParams.set(parameter, environment);
        const source = override ? submitter : form;
        const attribute = override ? "formaction" : "action";
        const previous = source.getAttribute(attribute);
        source.setAttribute(attribute, url.href);
        setTimeout(() => {
          if (source.getAttribute(attribute) !== url.href) return;
          if (previous === null) source.removeAttribute(attribute);
          else source.setAttribute(attribute, previous);
        }, 0);
      }
    }
    document.addEventListener("submit", event => scopeForm(event.target, event.submitter), true);
    const submit = HTMLFormElement.prototype.submit;
    HTMLFormElement.prototype.submit = function() {
      scopeForm(this);
      return submit.call(this);
    };
  }

  function bind() {
    document.documentElement.dataset.liveopsEnvironment = environment;
    const address = new URL(location.href);
    address.searchParams.set(parameter, environment);
    if (address.href !== location.href) history.replaceState(history.state, "", address);

    const fetchRequest = window.fetch;
    window.fetch = function(input, init) {
      const url = localURL(input instanceof Request ? input.url : input);
      if (businessAPI(url)) {
        const headers = new Headers(init?.headers ?? (input instanceof Request ? input.headers : undefined));
        headers.set(header, requestEnvironment(url));
        init = {...init, headers};
      }
      return fetchRequest.call(this, input, init);
    };
    const openXHR = XMLHttpRequest.prototype.open;
    XMLHttpRequest.prototype.open = function(method, input, ...args) {
      const result = openXHR.call(this, method, input, ...args);
      const url = localURL(input);
      if (businessAPI(url)) this.setRequestHeader(header, requestEnvironment(url));
      return result;
    };
    const openWindow = window.open;
    window.open = function(...args) {
      if (args[0]) {
        const scoped = scopedNavigation(args[0]);
        if (scoped) args[0] = scoped.href;
      }
      return openWindow.apply(this, args);
    };
    bindLinks();
    bindForms();
  }

  function readCSRFCookie() {
    const m = document.cookie.match(/(?:^|;\s*)hiops_csrf=([^;]+)/);
    return m ? decodeURIComponent(m[1]) : "";
  }

  function installCSRF() {
    if (window.__hiopsCSRFInstalled) return;
    window.__hiopsCSRFInstalled = true;
    const origFetch = window.fetch;
    window.fetch = function(input, init) {
      const method = (init?.method ?? (input instanceof Request ? input.method : "GET") ?? "GET").toUpperCase();
      if (method !== "GET" && method !== "HEAD" && method !== "OPTIONS") {
        const token = readCSRFCookie();
        const url = localURL(input instanceof Request ? input.url : input);
        if (token && url) {
          const headers = new Headers(init?.headers ?? (input instanceof Request ? input.headers : undefined));
          if (!headers.has("X-CSRF-Token")) headers.set("X-CSRF-Token", token);
          init = {...init, headers};
        }
      }
      return origFetch.call(this, input, init);
    };
    const origOpen = XMLHttpRequest.prototype.open;
    XMLHttpRequest.prototype.open = function(method, input, ...args) {
      const result = origOpen.call(this, method, input, ...args);
      const m = String(method || "GET").toUpperCase();
      if (m !== "GET" && m !== "HEAD" && m !== "OPTIONS") {
        const token = readCSRFCookie();
        if (token && localURL(input)) this.setRequestHeader("X-CSRF-Token", token);
      }
      return result;
    };
  }
  installCSRF();

  if (location.pathname.replace(/\/index\.html$/, "/") === settings) {
    // Management documents select their own target through the native settings route.
    document.addEventListener("liveops:business-page", bind, {once:true});
  } else {
    bind();
  }
})();
