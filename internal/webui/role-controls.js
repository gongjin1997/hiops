// Fixed role actions for the released Agent, Master and Router list rows.
(() => {
  "use strict";
  const types = {agent: "Agent", master: "Master", router: "Router"};
  const labels = {start: "启动", stop: "停止"};
  const terminal = new Set(["succeeded", "failed", "unknown", "expired"]);
  const states = {queued:"等待监督器领取", leased:"节点正在执行", succeeded:"已完成", failed:"失败", unknown:"结果待确认", expired:"未领取，已过期"};
  const prefix = "/liveops/api/v1/environments/";
  let access;

  function membership() {
    if (!access) {
      const scoped = document.querySelector('script[src="/liveops/page-environment.js"]')?.dataset.environment ||
        new URL(location.href).searchParams.get("viewEnvironment");
      access = fetch("/liveops/api/v1/environments", {credentials:"same-origin",cache:"no-store"})
        .then(async response => {
          if (!response.ok) throw new Error();
          const rows = await response.json();
          return rows.find(item => scoped ? item.id === scoped : item.selected);
        }).catch(() => { access = null; return null; });
    }
    return access;
  }

  window.LiveOpsRoleMembership = membership;

  function element(tag, text, className) {
    const node = document.createElement(tag);
    if (text) node.textContent = text;
    if (className) node.className = className;
    return node;
  }

  function openAction(member, role, action, id, row, refresh) {
    const dialog = element("dialog", "", "liveops-role-dialog");
    const heading = element("h2", labels[action] + types[role] + " 进程");
    heading.id = "liveops-role-dialog-title";
    dialog.setAttribute("aria-labelledby", heading.id);
    const target = element("p", member.name + " · " + (row.hostName || row.name) + (row.hostIp ? " · " + row.hostIp : ""));
    const report = element("p");
    report.setAttribute("role","status");
    const buttons = element("footer");
    const cancel = element("button","返回");
    const run = element("button","确认"+labels[action],"liveops-role-primary");
    buttons.append(cancel,run);
    dialog.append(heading,target,report,buttons);
    const opener = document.activeElement;
    document.body.append(dialog);
    let timer, requestId, sent = false, submitting = false, closed = false;
    const controller = new AbortController();
    const key = Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2,"0")).join("");
    function close() {
      if (submitting) return;
      closed = true;
      controller.abort();
      clearTimeout(timer);
      dialog.close();
      dialog.remove();
      if (opener?.isConnected) opener.focus({preventScroll:true});
    }
    const receiptPath = () => prefix + encodeURIComponent(member.id) + "/role-lifecycle/" + encodeURIComponent(requestId);
    function reviewForm() {
      const form = element("form");
      const title = element("label", "现场观察到的进程状态");
      const state = element("select");
      state.required = true;
      for (const [value,name] of [["","请选择现场状态"],["active","正在运行"],["inactive","已停止"]]) {
        const option = element("option",name);
        option.value = value;
        state.append(option);
      }
      title.append(state);
      const evidence = element("label","现场核对依据");
      const note = element("textarea");
      note.required = true;
      note.rows = 3;
      note.maxLength = 500;
      evidence.append(note);
      const submitReview = element("button","保存人工观察","liveops-role-primary");
      form.append(title,evidence,submitReview);
      dialog.insertBefore(form,buttons);
      run.hidden = true;
      state.focus();
      form.onsubmit = async event => {
        event.preventDefault();
        if (submitting || !note.value.trim()) return;
        submitting = true;
        cancel.disabled = submitReview.disabled = true;
        try {
          const response = await fetch(receiptPath()+"/review", {
            method:"POST",credentials:"same-origin",signal:controller.signal,
            headers:{"Content-Type":"application/json","X-LiveOps-Environment":member.id},
            body:JSON.stringify({state:state.value,note:note.value.trim()}),
          });
          const data = await response.json();
          if (!response.ok || data.needsReview || data.review?.source !== "manual") throw new Error(data.error || data.message || "不能确认这次复核。");
          form.remove();
          finish(data.status,data.message,data);
          refresh();
        } catch (error) {
          if (!closed) report.textContent = error.message;
        } finally {
          submitting = cancel.disabled = submitReview.disabled = false;
        }
      };
    }
    function finish(status, message, data = {}) {
      report.textContent = (message || states[status]) + (requestId ? " · " + requestId : "");
      if (data.review?.source === "manual") {
        report.textContent += " · 人工观察：" + (data.review.state === "active" ? "运行中" : "已停止");
      }
      report.dataset.status = status;
      run.hidden = true;
      cancel.textContent = "关闭";
      if (data.source === "site" && data.needsReview && requestId) {
        run.textContent = "登记现场核对";
        run.disabled = run.hidden = false;
        run.onclick = reviewForm;
      }
      if (status === "succeeded" || status === "failed") refresh();
    }
    async function poll() {
      try {
        const res = await fetch(receiptPath(),
          {credentials:"same-origin",cache:"no-store",signal:controller.signal});
        if (!res.ok) throw new Error(res.status === 403 ? "当前账号已无权查看这项操作。" : "未能读取进程回执。");
        const data = await res.json();
        if (closed) return;
        if (terminal.has(data.status)) { finish(data.status, data.message, data); return; }
        report.textContent = (states[data.status] || "正在核对回执") + " · " + requestId;
        timer = setTimeout(poll,1000);
      } catch (error) {
        if (closed) return;
        report.textContent = error.message + " 请求编号 " + requestId;
        run.hidden = false;
        run.disabled = false;
        run.textContent = "重新查询";
      }
    }
    async function submit() {
      if (submitting || closed) return;
      run.disabled = true;
      if (requestId) { run.hidden = true; await poll(); return; }
      submitting = true;
      cancel.disabled = true;
      report.textContent = "正在提交…";
      try {
        const res = await fetch("/liveops/agent-platform/api/"+role+"/"+action, {
          method:"POST",credentials:"same-origin",signal:controller.signal,
          headers:{"Content-Type":"application/json","Idempotency-Key":key,"Prefer":"respond-async","X-LiveOps-Environment":member.id},
          body:JSON.stringify({[role+"Id"]:id}),
        });
        const data = await res.json();
        if (!res.ok) throw new Error(data.error || data.message || "服务操作被拒绝。");
        if (data.requestId) requestId = data.requestId;
        if (data.conflict && labels[data.action]) heading.textContent = types[role] + " 已有" + labels[data.action] + "作业";
        if (data.status && terminal.has(data.status)) { finish(data.status,data.message,data); return; }
        if ((String(data.code)==="202" || data.conflict && data.status==="leased") && data.requestId) {
          sent = true;
          cancel.textContent = "关闭";
          run.hidden = true;
          report.textContent = (states[data.status] || "正在执行") + " · " + requestId;
          timer = setTimeout(poll,350);
        } else if (String(data.code)==="200") {
          finish("succeeded",data.message);
        } else {
          finish("failed", data.message || "服务操作未受理。");
        }
      } catch (error) {
        if (!closed) {
          report.textContent = error.message || "连接中断，可使用同一请求编号重试。";
          run.textContent = "重试提交";
        }
      } finally {
        submitting = false;
        cancel.disabled = false;
        if (!sent) run.disabled = false;
      }
    }
    cancel.onclick = close;
    run.onclick = submit;
    dialog.addEventListener("cancel", event => { event.preventDefault(); close(); });
    dialog.showModal();
    cancel.focus();
  }

  const observations = new Set();
  window.LiveOpsObserveDirectory = async function observeDirectory(action, submit, refresh, clearSelection, setBusy, notify) {
    if (observations.has(action)) return;
    observations.add(action);
    if (setBusy) setBusy(true);
    try {
      const result = await submit();
      if (String(result?.code) === "200") {
        if (clearSelection) clearSelection();
        notify.success(result.message || "节点目录已更新");
      } else {
        notify.warning(result?.message || result?.error || "未能完成节点目录核对");
      }
      // A partially observed batch can have committed valid individual rows.
      refresh();
    } catch (error) {
      notify.warning(error?.message || "读取节点观测结果失败");
    } finally {
      observations.delete(action);
      if (setBusy) setBusy(false);
    }
  };

  window.LiveOpsRoleAction = function RoleAction(props) {
    const {react:R, button, role, row, directory, foreign, refresh} = props;
    const [member,setMember] = R.useState(null);
    R.useEffect(() => {
      let mounted = true;
      membership().then(item => { if (mounted) setMember(item); });
      return () => { mounted = false; };
    }, []);
    if (!member || member.role !== "admin" || foreign || !directory) return null;
    const st = row.state == null ? null : Number(row.state);
    const actions = st === 0 ? ["stop"] : st === 1 || st === null ? ["start"] : ["start","stop"];
    return R.createElement(R.Fragment, null, ...actions.map(action => {
      const rootStart = role === "router" && Number(row.parentId) === -1 && action === "start";
      return R.createElement(button,{type:"link",key:action,disabled:rootStart,
        title:rootStart ? "节点平台无法启动根路由" : undefined,
        onClick:() => openAction(member,role,action,directory,row,refresh)}, labels[action]);
    }));
  };
})();
