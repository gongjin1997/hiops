// 页面渲染前按保存的外观加上 dark，深色模式刷新时不闪白。
// 单独一个文件：平台不允许页面里写内联脚本。逻辑同 src/lib/theme.ts，存储前缀同 src/config/app.ts。
try {
  var p = JSON.parse(localStorage.getItem('hiops:preferences') || 'null')
  var t = p && p.state && p.state.theme
  if (
    t === 'dark' ||
    (t === 'system' && window.matchMedia && matchMedia('(prefers-color-scheme: dark)').matches)
  )
    document.documentElement.classList.add('dark')
} catch (e) {}
