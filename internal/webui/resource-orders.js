(() => {
  const page = new URL(location.href);
  const environment = document.documentElement.dataset.liveopsEnvironment;
  if (!environment) return;
  const byId = id => document.getElementById(id);
  const form = byId("ro-form");
  const alert = byId("ro-alert");
  const save = byId("ro-submit");
  const refresh = byId("ro-refresh");
  const change = byId("ro-change");
  const report = byId("ro-report");
  const reportRetry = byId("ro-report-retry");
  const reportFeedback = byId("ro-report-feedback");
  const newOrder = byId("ro-new");
  const orderList = byId("ro-orders");
  const listFeedback = byId("ro-list-feedback");
  const listRefresh = byId("ro-list-refresh");
  const listMore = byId("ro-list-more");
  const orderPath = "/liveops/api/v1/resource-orders/csb";
  const base = "/liveops/opsAppDeploy/api/resStack/";
  const inputNames = ["template", "version", "macAliasName", "macNum"];
  const deployChoice = byId("ro-deploy");
  const applicationFields = byId("ro-application-fields");
  const optionsFeedback = byId("ro-options-feedback");
  const jobLink = byId("ro-deploy-job");
  let ownerApp = "";
  let canDeployApplication = false;
  let optionsRequest = 0;
  const activeStates = new Set(["create", "pending", "running"]);
  const pendingReports = new Set(["queued", "sending"]);
  const retryableReports = new Set(["rejected", "unconfirmed"]);
  const reportStatusText = {
    waiting: ["等待履约结果"], queued: ["等待发送"], sending: ["正在发送"],
    confirmed: ["订购方已确认", "good"], rejected: ["订购回报被拒绝", "bad"],
    unconfirmed: ["订购回报待确认", "warning"],
  };
  const friendlyErrors = new Set([
    "当前环境尚未登记 CSB 订单保存和执行操作", "当前账号没有本环境资源开通权限",
    "请同时选择有效的部署应用模板和配置标签", "当前环境找不到所选的应用模板", "当前环境找不到所选的配置标签",
    "配置标签缺少应用模板声明的参数", "部署配置与应用模板声明的参数类型不一致", "部署配置中的主机引用与订单节点不一致",
    "当前账号没有本环境应用部署或配置替换权限", "所选配置标签需要包含可替换的参数，且不能超过 9999 项",
    "订单号已用于其他 CSB 请求", "订单号、模板、版本、主机别名或主机数量无效",
  ]);
  let draft = history.state?.csbOrderDraft;
  if (draft?.environment !== environment || !/^[a-f0-9]{32}$/.test(draft?.orderId || "")) draft = null;
  let stackId = page.searchParams.get("stackId") || "";
  const isStackId = id => typeof id === "string" && /^[a-zA-Z0-9_.-]{1,128}$/.test(id);
  if (!isStackId(stackId)) stackId = "";
  let pending = false;
  let retryingReport = false;
  let reading = false;
  let readAgain = false;
  let timer;
  let current;
  let configured = false;
  let canCreate = false;
  let canControl = false;
  let readingList = false;
  let refreshListAgain = false;
  let nextCursor = "";
  const orders = new Map();
  const orderBadges = new Map();

  function showError(message = "") {
    alert.textContent = message;
    alert.hidden = !message;
  }

  async function request(path, genericError, data) {
    let response;
    try {
      response = await fetch(path, {
        credentials: "same-origin", cache: "no-store",
        headers: {"X-LiveOps-Environment": environment, ...(data === undefined ? {} : {"Content-Type": "application/json"})},
        ...(data === undefined ? {} : {method: "POST", body: JSON.stringify(data)}),
      });
    } catch {
      throw new Error(genericError);
    }
    if (response.status === 401) {
      location.replace("/liveops/login?returnTo=" + encodeURIComponent(location.pathname + location.search));
      throw new Error("请重新登录。");
    }
    if (response.status === 403) throw new Error("当前账号没有在此环境执行该操作的权限。");
    const body = await response.json().catch(() => null);
    if (!response.ok || String(body?.code) !== "200") {
      const detail = body?.message || body?.msg;
      throw new Error(friendlyErrors.has(detail) ? detail : genericError);
    }
    return body;
  }

  const post = (path, data, error) => request(path, error, data);

  function showReportFeedback(message = "", failed = false) {
    reportFeedback.textContent = message;
    reportFeedback.hidden = !message;
    if (failed) reportFeedback.dataset.tone = "bad";
    else delete reportFeedback.dataset.tone;
  }

  function updateActions() {
    byId("ro-create").hidden = !configured || !canCreate || Boolean(stackId);
    byId("ro-deploy-choice").hidden = !canDeployApplication;
    newOrder.hidden = !configured || !canCreate;
    change.hidden = !canControl || !current || !activeStates.has(current.status) && !(current.status === "stop" && current.resumable);
    byId("ro-report-actions").hidden = !current?.reportRetryable;
    reportRetry.disabled = pending || retryingReport;
  }

  function newDraftID() {
    return Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, "0")).join("");
  }

  function viewOrder(id, focus = false) {
    stackId = id;
    current = null;
    updateActions();
    byId("ro-read").hidden = !id;
    byId("ro-summary").hidden = true;
    byId("ro-stages").hidden = true;
    report.hidden = true;
    byId("ro-job-link").hidden = true;
    jobLink.removeAttribute("href");
    showReportFeedback();
    change.hidden = true;
    clearTimeout(timer);
    if (!id) return;
    byId("ro-status").textContent = "读取中";
    delete byId("ro-status").dataset.tone;
    if (focus) byId("ro-read-title").focus();
    void readOrder();
  }

  const phaseInfo = {
    "csb-save-queued": [0, "等待保存"],
    "csb-save-sending": [0, "正在保存"],
    "csb-save-unconfirmed": [0, "保存待核对", "warning"],
    "csb-save-rejected": [0, "保存失败", "bad"],
    "csb-execute-queued": [1, "等待执行"],
    "csb-execute-sending": [1, "正在执行"],
    "csb-execute-unconfirmed": [1, "执行待核对", "warning"],
    "csb-execute-rejected": [1, "执行失败", "bad"],
    "csb-receipt-conflict": [2, "回执待核对", "warning"],
    "csb-poll": [2, "正在核对资源"],
    "csb-awaiting-node-handoff": [3, "等待主机明细", "warning"],
    "csb-awaiting-nodes": [3, "等待节点确认", "warning"],
    "csb-deploy-queued": [4, "等待部署应用"],
    "csb-deploy-running": [4, "正在部署应用"],
    "csb-deploy-failed": [4, "应用部署失败", "bad"],
    "csb-deploy-timeout": [4, "应用部署超时", "warning"],
    "csb-deploy-stopped": [4, "应用部署已停止", "warning"],
    "csb-finished": [4, "已完成", "good"],
    "csb-rejected": [2, "资源订购失败", "bad"],
  };
  const statusText = {
    create: ["等待处理"], pending: ["等待处理"], running: ["处理中"],
    success: ["已完成", "good"], fail: ["处理失败", "bad"], timeout: ["等待超时", "warning"],
    stop: ["已暂停", "warning"], unconfirmed: ["等待核对", "warning"],
  };
  const stepNames = ["保存订单", "执行订单", "核对资源", "确认节点"];

  function setBadge(badge, text, tone = "") {
    badge.textContent = text;
    if (tone) badge.dataset.tone = tone;
    else delete badge.dataset.tone;
  }

  function orderBadge(order, nodeStatus) {
    const phase = phaseInfo[order.providerPhase];
    if (order.status === "fail" && nodeStatus === "fail") return ["节点确认失败", "bad"];
    if (phase && ["csb-deploy-failed","csb-deploy-timeout","csb-deploy-stopped"].includes(order.providerPhase)) return phase.slice(1);
    if (phase && (activeStates.has(order.status) || order.status === "unconfirmed" || order.status === "fail" && phase[2])) return phase.slice(1);
    return statusText[order.status] || ["等待核对", "warning"];
  }

  function orderURL(id) {
    const url = new URL(location.href);
    if (id) url.searchParams.set("stackId", id);
    else url.searchParams.delete("stackId");
    return url;
  }

  function renderList() {
    orderBadges.clear();
    const rows = Array.from(orders.values(), order => {
      const row = document.createElement("li");
      row.className = "ro-order";
      const identity = document.createElement("div");
      identity.className = "ro-order-identity";
      const orderNumber = document.createElement("strong");
      orderNumber.textContent = order.orderId || order.id;
      const metadata = document.createElement("span");
      metadata.className = "ro-order-meta";
      metadata.textContent = [order.template, order.version, order.createTime].filter(Boolean).join(" · ");
      identity.append(orderNumber, metadata);
      const badge = document.createElement("span");
      badge.className = "ro-status";
      setBadge(badge, ...orderBadge(order, order.nodeStatus));
      orderBadges.set(order.id, badge);
      const link = document.createElement("a");
      link.href = orderURL(order.id);
      link.textContent = "打开订单";
      link.setAttribute("aria-label", "打开订单 " + orderNumber.textContent);
      link.addEventListener("click", event => {
        if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        if (pending) return;
        history.pushState(history.state, "", link.href);
        showError();
        viewOrder(order.id, true);
      });
      row.append(identity, badge, link);
      return row;
    });
    orderList.replaceChildren(...rows);
    orderList.hidden = !rows.length;
    byId("ro-list-more-actions").hidden = !nextCursor;
  }

  async function readList(append = false) {
    if (readingList) {
      if (!append) refreshListAgain = true;
      return;
    }
    const cursor = append ? nextCursor : "";
    const detailAtRequest = current;
    if (append && !cursor) return;
    readingList = true;
    listRefresh.disabled = true;
    listMore.disabled = true;
    if (!orders.size) listFeedback.textContent = "正在读取订单列表…";
    delete listFeedback.dataset.tone;
    const loadError = "无法读取订单列表。请刷新列表后再试。";
    const params = new URLSearchParams({limit: "20"});
    if (cursor) params.set("before", cursor);
    try {
      const {data} = await request(orderPath + "?" + params, loadError);
      if (!Array.isArray(data?.orders)) throw new Error(loadError);
      if (!append) orders.clear();
      for (const row of data.orders) {
        if (!isStackId(row?.id)) continue;
        const fields = ["id", "orderId", "template", "version", "status", "providerPhase", "createTime"];
        const entry = Object.fromEntries(fields.map(key => [key, typeof row[key] === "string" ? row[key] : ""]));
        if (current !== detailAtRequest && current?.id === row.id && current.fulfillment) {
          Object.assign(entry, current.fulfillment);
        }
        orders.set(row.id, entry);
      }
      nextCursor = typeof data.nextCursor === "string" && data.nextCursor !== cursor ? data.nextCursor : "";
      configured = data.configured === true;
      canCreate = data.canCreate === true;
      canControl = data.canControl === true;
      const newOwner = typeof data.ownerApp === "string" ? data.ownerApp : "";
      const mayDeploy = data.canDeployApplication === true;
      const initialize = !canDeployApplication && mayDeploy && draft?.deployAppId && draft?.deployConfId;
      if (ownerApp !== newOwner || !mayDeploy) resetApplication();
      ownerApp = newOwner;
      canDeployApplication = mayDeploy;
      if (initialize) {
        deployChoice.checked = true;
        void chooseApplication(draft);
      }
      byId("ro-not-configured").hidden = configured;
      listFeedback.textContent = orders.size ? "" : "当前环境暂无订单。";
      renderList();
    } catch (error) {
      configured = false;
      canCreate = false;
      canControl = false;
      canDeployApplication = false;
      resetApplication();
      byId("ro-not-configured").hidden = true;
      if (!append) {
        orders.clear();
        nextCursor = "";
        renderList();
      }
      listFeedback.textContent = error.message;
      listFeedback.dataset.tone = "bad";
    } finally {
      updateActions();
      readingList = false;
      listRefresh.disabled = false;
      listMore.disabled = false;
      if (refreshListAgain) {
        refreshListAgain = false;
        void readList();
      }
    }
  }

  const completeStage = ["已完成", "good"];
  const notStarted = ["未开始"];
  const reviewStage = ["等待核对", "warning"];
  const writeStageText = {
    queued: ["等待处理"],
    sending: ["正在处理"],
    accepted: completeStage,
    rejected: ["供应商已拒绝", "bad"],
    unconfirmed: ["回执待核对", "warning"],
  };

  function writeStage(status, phase, name, paused) {
    const prefix = "csb-" + name + "-";
    const observed = status || (phase?.startsWith(prefix) ? phase.slice(prefix.length) : "");
    if (observed === "queued" && paused) return statusText.stop;
    return Object.hasOwn(writeStageText, observed) ? writeStageText[observed] : null;
  }

  function fulfillmentStages(order, compute, node) {
    const phase = compute?.providerPhase || order.providerPhase;
    const paused = order.status === "stop";
    let saved = writeStage(compute?.csbSaveStatus, phase, "save", paused);
    let executed = writeStage(compute?.csbExecuteStatus, phase, "execute", paused);
    const saveBlocked = ["rejected", "unconfirmed"].includes(compute?.csbSaveStatus)
      || ["csb-save-rejected", "csb-save-unconfirmed", "csb-receipt-conflict"].includes(phase);
    const executeRejected = compute?.csbExecuteStatus === "rejected" || phase === "csb-execute-rejected";
    const inCompute = phase === "csb-poll";
    const handedOff = [
      "csb-awaiting-node-handoff", "csb-awaiting-nodes", "csb-node-timeout", "csb-finished",
    ].includes(phase);
    const computeCompleted = handedOff || compute?.status === "success";
    const detailStarted = inCompute || computeCompleted || (phase === "csb-rejected" && compute?.csbExecuteStatus === "accepted");
    const historyMayHaveProgress = !phase && !!compute && compute.status !== "create";

    if (!saved) {
      if (phase === "csb-receipt-conflict") saved = ["回执待核对", "warning"];
      else if (executed) saved = completeStage;
      else saved = detailStarted || historyMayHaveProgress || phase === "csb-rejected" ? reviewStage : notStarted;
    }
    if (!executed) {
      executed = !saveBlocked && (detailStarted || historyMayHaveProgress || phase === "csb-rejected") ? reviewStage : notStarted;
    }

    let detail = notStarted;
    if (computeCompleted) detail = completeStage;
    else if (!saveBlocked && !executeRejected) {
      if (detailStarted || phase === "csb-timeout") {
        const state = compute?.status;
        if (state === "fail") detail = ["资源核对失败", "bad"];
        else if (state === "timeout" || phase === "csb-timeout") detail = statusText.timeout;
        else if (paused || state === "stop") detail = statusText.stop;
        else if (compute?.providerStatus === "unconfirmed") detail = reviewStage;
        else detail = ["正在核对资源"];
      } else if (historyMayHaveProgress || phase === "csb-rejected") {
        detail = paused ? statusText.stop : reviewStage;
      }
    }

    let nodes = notStarted;
    if (node?.status === "success") nodes = completeStage;
    else if (node?.status === "fail") nodes = ["节点确认失败", "bad"];
    else if (node?.status === "timeout" || phase === "csb-node-timeout") nodes = statusText.timeout;
    else if (node?.status === "stop" || paused && (node || handedOff)) nodes = statusText.stop;
    else if (node || phase === "csb-awaiting-nodes") {
      const expected = Number(node?.requiredNodes);
      const seen = Number(node?.confirmedNodes);
      nodes = Number.isInteger(expected) && expected > 0 && Number.isInteger(seen) && seen >= 0 && seen <= expected
        ? ["已确认 " + seen + " / " + expected, "warning"] : ["等待节点确认", "warning"];
    } else if (phase === "csb-awaiting-node-handoff") nodes = ["等待主机明细", "warning"];
    else if (phase === "csb-finished") nodes = completeStage;
    return [saved, executed, detail, nodes];
  }

  function renderOrder(order) {
    const reportStatus = order.subscriptionReportStatus;
    const hasReport = Object.hasOwn(reportStatusText, reportStatus);
    current = {
      status: order.status, resumable: order.stopScope === "scheduler", reportStatus,
      reportRetryable: retryableReports.has(reportStatus) && order.subscriptionReportRetryable === true,
    };
    report.hidden = !hasReport;
    if (hasReport) setBadge(byId("ro-report-status"), ...reportStatusText[reportStatus]);
    if (!hasReport || reportStatus === "confirmed") showReportFeedback();
    const tasks = Array.isArray(order.tasks) ? order.tasks : [];
    const computeTask = tasks.find(task => task?.taskType === "createEC2");
    const nodeTask = tasks.find(task => task?.taskType === "initAgent");
    const presentation = orderBadge(order, nodeTask?.status);
    setBadge(byId("ro-status"), ...presentation);
    const fulfillment = {status: order.status, providerPhase: order.providerPhase, nodeStatus: nodeTask?.status};
    Object.assign(current, {id: order.id, fulfillment});
    const entry = orders.get(order.id);
    if (entry) Object.assign(entry, fulfillment);
    const listBadge = orderBadges.get(order.id);
    if (listBadge) setBadge(listBadge, ...presentation);
    for (const [node, field] of [["ro-template", "template"], ["ro-version", "version"], ["ro-alias", "macAliasName"], ["ro-number", "macNum"]]) {
      const value = order[field];
      byId(node).textContent = typeof value === "string" || typeof value === "number" ? String(value) : "—";
    }
    const stages = fulfillmentStages(order, computeTask, nodeTask);
    const names = stepNames.slice();
    const application = tasks.find(task => task?.taskType === "deployApp");
    if (application || order.deployAppId) {
      names.push("部署应用");
      let state = application?.status === "unconfirmed" || order.historicalDeploymentStatus === "unconfirmed" ? reviewStage : notStarted;
      if (application?.status === "success") state = completeStage;
      else if (application?.status === "fail") state = ["应用部署失败", "bad"];
      else if (application?.status === "timeout") state = ["应用部署超时", "warning"];
      else if (application?.status === "stop" || order.status === "stop" && application?.status === "running") state = statusText.stop;
      else if (application?.status === "running") state = ["正在部署应用"];
      else if (order.providerPhase === "csb-deploy-queued") state = ["等待部署应用"];
      stages.push(state);
    }
    const jobId = application?.execResult?.jobId;
    byId("ro-job-link").hidden = !isStackId(jobId);
    if (isStackId(jobId)) {
      const url = new URL("/liveops/appdeploy/", location.origin);
      url.searchParams.set("viewEnvironment", environment);
      url.hash = "/application/stack/" + encodeURIComponent(jobId) + "/logs";
      jobLink.href = url.href;
    } else jobLink.removeAttribute("href");
    byId("ro-stages").replaceChildren(...names.map((name, i) => {
      const li = document.createElement("li");
      const label = document.createElement("span");
      label.textContent = name;
      const badge = document.createElement("span");
      badge.className = "ro-status";
      setBadge(badge, ...stages[i]);
      li.append(label, badge);
      return li;
    }));
    byId("ro-summary").hidden = false;
    byId("ro-stages").hidden = false;
    updateActions();
    change.textContent = order.status === "stop" ? "继续订单" : "暂停订单";
  }

  async function readOrder() {
    if (!stackId) return;
    if (reading) {
      readAgain = true;
      return;
    }
    readAgain = false;
    clearTimeout(timer);
    const id = stackId;
    reading = true;
    refresh.disabled = true;
    try {
      const body = await post(base + "queryService", {operation: "querytask", id}, "无法读取订单。请刷新状态后再试。");
      if (id !== stackId) return;
      const order = Array.isArray(body.data) ? body.data.find(row => row?.id === id) : null;
      if (!order) throw new Error("当前环境中找不到此订单。");
      renderOrder(order);
      showError();
    } catch (error) {
      if (id !== stackId) return;
      showError(error.message);
      if (!current) setBadge(byId("ro-status"), "未能读取", "warning");
    } finally {
      reading = false;
      refresh.disabled = false;
      if (stackId && (id !== stackId || readAgain)) void readOrder();
      else if (activeStates.has(current?.status) || pendingReports.has(current?.reportStatus)) {
        timer = setTimeout(readOrder, 5000);
      }
    }
  }

  function resetApplication() {
    optionsRequest++;
    deployChoice.checked = false;
    applicationFields.hidden = true;
    applicationFields.disabled = true;
    form.elements.deployAppId.replaceChildren();
    form.elements.deployConfId.replaceChildren();
    optionsFeedback.textContent = "";
  }

  async function chooseApplication(selected = {}) {
    if (!deployChoice.checked || !canDeployApplication) { resetApplication(); return; }
    const attempt = ++optionsRequest;
    applicationFields.hidden = false;
    applicationFields.disabled = false;
    const models = form.elements.deployAppId;
    const labels = form.elements.deployConfId;
    models.replaceChildren(new Option("请选择应用模板", ""));
    labels.replaceChildren(new Option("请选择配置标签", ""));
    optionsFeedback.textContent = "正在读取本环境的模板和标签…";
    try {
      const loadError = "无法读取本环境的模板或配置标签。请重新选择部署应用以重试。";
      const prefix = "/liveops/opsAppDeploy/api/";
      const modelRequest = async () => {
        const result = new Map();
        for (let n = 1;; n++) {
          const page = await post(prefix + "appModel/query", {pageNum: n, pageSize: 100}, loadError);
          if (attempt !== optionsRequest) return [];
          if (!Array.isArray(page.data)) throw new Error(loadError);
          for (const item of page.data) {
            if (item.appId === ownerApp && isStackId(item.amId)) result.set(item.amId, item);
          }
          if (page.data.length < 100 || n * 100 >= Number(page.total)) return [...result.values()];
        }
      };
      const [templates, configs] = await Promise.all([modelRequest(), post(prefix + "deploy/queryConfigs", {queryType: "labels"}, loadError)]);
      if (attempt !== optionsRequest) return;
      if (!Array.isArray(configs.data)) throw new Error(loadError);
      for (const item of templates) {
        models.add(new Option([item.amName || item.amId, item.amVersion].filter(Boolean).join(" · "), item.amId));
      }
      for (const item of configs.data) {
        if (isStackId(item.confId)) labels.add(new Option(item.labelName || item.confId, item.confId));
      }
      models.value = selected.deployAppId || "";
      labels.value = selected.deployConfId || "";
      optionsFeedback.textContent = models.options.length < 2 || labels.options.length < 2 ? "本环境需要至少一个应用模板和一个配置标签。" : "";
    } catch (error) {
      if (attempt === optionsRequest) optionsFeedback.textContent = error.message;
    }
  }

  deployChoice.addEventListener("change", () => void chooseApplication());
  if (draft) {
    for (const key of inputNames) if (typeof draft[key] === "string") form.elements[key].value = draft[key];
  }
  form.addEventListener("submit", async event => {
    event.preventDefault();
    if (pending || !configured || !canCreate || stackId) return;
    const payload = Object.fromEntries(inputNames.map(key => [key, form.elements[key].value.trim()]));
    if (inputNames.some(key => !payload[key])) {
      showError("请补全订单信息。");
      return;
    }
    if (deployChoice.checked && canDeployApplication) {
      payload.deployAppId = form.elements.deployAppId.value;
      payload.deployConfId = form.elements.deployConfId.value;
      if (!payload.deployAppId || !payload.deployConfId) { showError("请同时选择应用模板和配置标签。"); return; }
    }
    payload.orderId = draft?.orderId || newDraftID();
    draft = {...payload, environment};
    history.replaceState({...history.state, csbOrderDraft: draft}, "");
    showError();
    pending = true;
    byId("ro-fields").disabled = true;
    save.disabled = true;
    save.textContent = "提交中…";
    try {
      const response = await post(orderPath, payload, "提交未确认。请保留当前表单并重试。");
      if (!isStackId(response.stackId)) throw new Error("未能读取订单回执。请保留当前表单并重试。");
      draft = null;
      history.replaceState(null, "", orderURL(response.stackId));
      viewOrder(response.stackId, true);
      void readList();
    } catch (error) {
      showError(error.message);
    } finally {
      pending = false;
      byId("ro-fields").disabled = false;
      save.disabled = false;
      save.textContent = "提交订单";
    }
  });

  listRefresh.addEventListener("click", () => void readList());
  listMore.addEventListener("click", () => void readList(true));
  refresh.addEventListener("click", readOrder);
  change.addEventListener("click", async () => {
    if (pending || !canControl || !current || !stackId) return;
    pending = true;
    change.disabled = true;
    newOrder.disabled = true;
    clearTimeout(timer);
    try {
      await post(base + "modifyStatckStatus", {stackId, newStatus: current.status === "stop" ? "running" : "stop"},
                 "无法更新订单。请刷新状态后再试。");
      await readOrder();
      void readList();
    } catch (error) {
      showError(error.message);
    } finally {
      pending = false;
      change.disabled = false;
      newOrder.disabled = false;
    }
  });

  reportRetry.addEventListener("click", async () => {
    if (pending || retryingReport || !current?.reportRetryable || !stackId) return;
    const id = stackId;
    retryingReport = true;
    updateActions();
    reportRetry.textContent = "正在提交…";
    showReportFeedback();
    try {
      await post(orderPath + "/" + encodeURIComponent(id) + "/report/retry", {},
                 "无法确认重试请求。请刷新状态后再试。");
      if (id !== stackId) return;
      showReportFeedback("已提交回报重试。");
      await readOrder();
    } catch (error) {
      if (id === stackId) showReportFeedback(error.message, true);
    } finally {
      retryingReport = false;
      reportRetry.textContent = "重试订购回报";
      updateActions();
    }
  });

  newOrder.addEventListener("click", () => {
    if (pending || !configured || !canCreate) return;
    history.replaceState(null, "", orderURL(""));
    draft = null;
    form.reset();
    resetApplication();
    showError();
    viewOrder("");
    form.elements.template.focus();
  });
  addEventListener("popstate", () => {
    const id = new URL(location.href).searchParams.get("stackId");
    showError();
    viewOrder(isStackId(id) ? id : "");
  });
  if (stackId) viewOrder(stackId);
  void readList();
})();
