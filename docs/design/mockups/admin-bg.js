// 系统管理 › 环境：列表页背景，供弹层设计稿复用。
document.write(`
  <section class="card fill">
    <div class="toolbar"><div class="input" style="width:280px"><i data-i="search"></i><input placeholder="搜索环境名称"></div><div class="select" style="width:140px"><span class="value placeholder">类型</span><i data-i="chev-down" class="chev"></i></div><div class="right"><button class="btn icon" aria-label="刷新"><i data-i="refresh"></i></button><span class="vsep"></span><button class="btn primary"><i data-i="plus"></i>新建环境</button></div></div>
    <div class="table-wrap"><table class="table"><thead><tr><th style="width:28%">环境名称</th><th>类型</th><th>成员</th><th>我的角色</th><th>说明</th><th style="width:180px">操作</th></tr></thead><tbody>
      ${[["华东生产", "error", "生产", 18, "环境管理员", "华东区生产集群"], ["华东预发布", "warning", "预发布", 12, "环境管理员", "发布前验证"], ["研发联调", "success", "开发", 31, "环境操作员", "—"], ["演示环境", "", "自定义", 4, "只读成员", "带样例节点和制品"]].map(([n, c, t, m, r, d]) => `<tr><td><a class="name" href="#">${n}</a></td><td><span class="tag ${c}">${t}</span></td><td class="num">${m}</td><td>${r}</td><td class="muted">${d}</td><td><span class="actions"><button class="btn link">编辑</button><button class="btn link">成员</button><button class="btn link">更多 <i data-i="chev-down"></i></button></span></td></tr>`).join("")}
    </tbody></table></div>
    <div class="table-foot"><span class="muted">共 4 条</span></div>
  </section>`);
