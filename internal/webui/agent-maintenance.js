(() => {
  "use strict";
  const labels = {install:"安装", upgrade:"升级", uninstall:"卸载"};
  const states = {
    queued:"等待监督器领取", leased:"监督器正在执行", succeeded:"已完成", failed:"维护失败",
    rolled_back:"新发行启动失败，已恢复上一发行", expired:"领取前已过期", unknown:"结果待核对，请查看主机与原操作日志",
  };
  const pending = new Set(["queued", "leased"]);

  function element(tag, text) {
    const node = document.createElement(tag);
    if (text) node.textContent = text;
    return node;
  }

  async function open(member, directory, row, refresh, legacy) {
    const dialog = element("dialog");
    dialog.className = "liveops-role-dialog";
    const heading = element("h2", "平台 Agent 维护");
    heading.id = "liveops-agent-maintenance-title";
    dialog.setAttribute("aria-labelledby", heading.id);
    const target = element("p", member.name + " · " + (row.hostName || row.name || directory));
    const status = element("p", "正在核对 Agent 目录与监督器…");
    status.setAttribute("role", "status");
    const close = element("button", "关闭");
    const footer = element("footer");
    footer.append(close);
    dialog.append(heading, target, status, footer);
    const opener = document.activeElement;
    dialog.classList.add("liveops-agent-maintenance-dialog");
    const controller = new AbortController();
    let timer, submitting = false, submittedID;
    const scope = encodeURIComponent(member.id);
    const scoped = "/liveops/api/v1/environments/" + scope;
    const headers = {"X-LiveOps-Environment": member.id};

    async function request(path, options = {}) {
      const response = await fetch(path, {
        credentials:"same-origin", cache:"no-store", signal:controller.signal, ...options,
        headers:{...headers, ...options.headers},
      });
      const body = await response.json();
      if (!response.ok) throw new Error(body.error || "无法读取 Agent 维护状态。");
      return body;
    }

    function hide() {
      if (submitting) return;
      controller.abort();
      clearTimeout(timer);
      dialog.close();
      dialog.remove();
      if (opener?.isConnected) opener.focus();
    }
    close.onclick = hide;
    dialog.addEventListener("cancel", event => { event.preventDefault(); hide(); });

    function receipt(job) {
      dialog.querySelector("[data-maintenance-receipt]")?.remove();
      const result = element("section");
      result.dataset.maintenanceReceipt = "";
      const state = element("p");
      state.setAttribute("role", "status");
      const link = element("a", "原操作日志 #" + job.operateLogId);
      link.href = scoped + "/agent-maintenance/logs/" + encodeURIComponent(job.operateLogId);
      link.target = "_blank";
      link.rel = "noopener";
      const details = element("p", "维护编号 " + job.requestId);
      result.append(state, details, link);
      dialog.insertBefore(result, footer);
      const path = new URL(job.statusUrl, location.origin);
      if (path.origin !== location.origin || !path.pathname.startsWith(scoped + "/nodes/")) {
        state.textContent = "作业链接不属于当前环境。";
        return;
      }
      async function read() {
        try {
          const current = await request(path.pathname);
          state.textContent = labels[current.action] + " · " + (states[current.status] || current.status) +
            (current.appliedVersion ? " · 已应用 " + current.appliedVersion : "");
          state.dataset.status = current.status;
          if (pending.has(current.status)) timer = setTimeout(read, 750);
          else if (job.requestId === submittedID) refresh();
        } catch (error) {
          if (!controller.signal.aborted) state.textContent = "回执暂不可读，可关闭窗口后从同一 Agent 行重新查看。";
        }
      }
      read();
    }

    document.body.append(dialog);
    dialog.showModal();
    close.focus();
    try {
      const model = await request(scoped + "/agent-directory/" + encodeURIComponent(directory) + "/maintenance");
      target.textContent = member.name + (model.deploymentEnvironment ? " / " + model.deploymentEnvironment : "") + " · " + model.hostName + " · " + model.hostIp;
      status.textContent = "本操作管理平台 Agent 进程。";
      if (model.directoryId !== Number(directory) || model.hostName !== row.hostName || model.hostIp !== row.hostIp) {
        status.textContent = "此目录行已变更，请刷新 Agent 列表后重试。";
        return;
      }
      if (!model.binding) {
        status.textContent = "此 Agent 没有经过平台核实的受管监督器。";
        if (model.legacySite) {
          status.textContent = "此主机已登记旧站点维护。";
          const start = element("button", "显示旧站点操作");
          start.onclick = () => { hide(); legacy(); };
          footer.prepend(start);
        }
        return;
      }
      if (model.latest) receipt(model.latest);
      if (model.latest && (pending.has(model.latest.status) || model.latest.status === "unknown")) return;
      if (!model.candidates.length && !model.canUninstall) {
        status.textContent = "当前凭据下没有经监督器验证的 Agent 候选发行。";
        return;
      }
      const form = element("form");
      const action = element("select");
      for (const [value, label] of Object.entries(labels)) {
        const option = element("option", label);
        option.value = value;
        option.disabled = value === "uninstall" ? !model.canUninstall : !model.candidates.length;
        action.append(option);
      }
      const actionLabel = element("label", "维护动作");
      actionLabel.append(action);
      const versionLabel = element("label", "已验证发行");
      const version = element("select");
      const blank = element("option", "请选择版本");
      blank.value = "";
      version.append(blank);
      for (const candidate of model.candidates) {
        const option = element("option", candidate.version);
        option.value = candidate.version;
        version.append(option);
      }
      versionLabel.append(version);
      const impact = element("p");
      const send = element("button", "确认提交");
      send.className = "liveops-role-primary";
      let submission;
      function update() {
        versionLabel.hidden = action.value === "uninstall";
        version.disabled = versionLabel.hidden;
        version.required = !versionLabel.hidden;
        impact.textContent = versionLabel.hidden
          ? "卸载会停止并移除受管平台 Agent 进程，暂停该主机的平台心跳与任务领取。监督器、目录记录和业务服务保留。"
          : "监督器会核验所选发行并启动 Agent。升级启动失败时，监督器会尝试恢复上一发行。";
        send.disabled = !action.value || !versionLabel.hidden && !version.value;
      }
      action.onchange = version.onchange = update;
      update();
      form.append(actionLabel, versionLabel, impact, send);
      dialog.insertBefore(form, status);
      close.textContent = "取消";
      form.onsubmit = async event => {
        event.preventDefault();
        if (submitting || send.disabled) return;
        if (!submission) {
          const selected = model.candidates.find(item => item.version === version.value);
          submission = {
            action: action.value,
            version: action.value === "uninstall" ? "" : selected.version,
            sha: action.value === "uninstall" ? "" : selected.sha256,
            key:Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2,"0")).join(""),
          };
        }
        submitting = close.disabled = send.disabled = action.disabled = version.disabled = true;
        status.textContent = "正在提交…";
        try {
          const job = await request("/liveops/agent-platform/api/agent/" + submission.action, {
            method:"POST",
            headers:{"Content-Type":"application/json", "Idempotency-Key":submission.key,
              "X-LiveOps-Agent-Binding":model.binding, "X-LiveOps-Agent-Candidate":submission.sha},
            body:JSON.stringify({agentId:directory, version:submission.version}),
          });
          if (!job.requestId || !job.operateLogId || !job.statusUrl) {
            status.textContent = job.message || "维护任务未受理。";
            form.remove();
            return;
          }
          clearTimeout(timer);
          submittedID = job.requestId;
          form.remove();
          status.textContent = "已提交。可关闭窗口，从同一 Agent 行重新打开回执。";
          receipt(job);
        } catch {
          status.textContent = "提交结果待核对。可使用同一请求重试，或关闭后重新打开，查看最近回执。";
          send.textContent = "使用同一请求重试";
          send.disabled = false;
        } finally {
          submitting = close.disabled = false;
          close.textContent = "关闭";
        }
      };
    } catch (error) {
      if (!controller.signal.aborted) status.textContent = error.message;
    }
  }

  window.LiveOpsAgentMaintenance = function AgentMaintenance({react:R,button,directory,row,refresh,legacy}) {
    const [member,setMember] = R.useState(null);
    R.useEffect(() => {
      let mounted = true;
      window.LiveOpsRoleMembership().then(value => { if (mounted) setMember(value); });
      return () => { mounted = false; };
    }, []);
    const [site,setSite] = R.useState(false);
    if (member?.role !== "admin" || !directory) return null;
    if (site) return legacy();
    return R.createElement(button,{type:"link",onClick:() => open(member,directory,row,refresh,() => setSite(true))},"Agent 维护");
  };
})();
