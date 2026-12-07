(() => {
  const script = document.currentScript;
  function section() {
    return (location.hash.slice(1).split("?")[0] || "/").replace(/\/$/, "") || "/";
  }
  const routes = /* businesspage/routes.json */ null;
  const managed = new Set(routes.managedSettings);
  const native = managed.has(section());
  const load = (src, type) => new Promise((ok, fail) => {
    const tag = document.createElement("script"); tag.src = src; if (type) tag.type = type;
    tag.onload = ok; tag.onerror = fail; document.head.append(tag);
  });
  function stylesheet(href) {
    const tag = document.createElement("link"); tag.rel = "stylesheet"; tag.href = href; document.head.append(tag);
  }
  window.addEventListener("hashchange", () => { if(managed.has(section()) !== native) location.reload(); });
  async function boot(){
    if(native){
      document.documentElement.lang="zh-CN"; document.title="系统管理 · LiveOps";
      const root=document.createElement("div");root.id="root";document.body.replaceChildren(root);
      stylesheet(script.dataset.nativeCss);await load(script.dataset.nativeJs,"module");
    }else{
      document.dispatchEvent(new Event("liveops:business-page"));
      stylesheet(script.dataset.moduleCss);
      for(const src of JSON.parse(script.dataset.moduleJs))await load(src);
    }
  }
  boot().catch(()=>{document.body.textContent="系统管理页面资源加载失败，请刷新重试。";});
})();
