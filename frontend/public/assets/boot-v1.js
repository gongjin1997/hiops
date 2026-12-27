// 渲染前按保存的外观给 <html> 加 dark。键名和取值与 src/lib/theme.ts 一致。
try {
  var t = JSON.parse(localStorage.getItem('hiops.pref.theme') || '"system"')
  if (t === 'dark' || (t !== 'light' && window.matchMedia && matchMedia('(prefers-color-scheme: dark)').matches))
    document.documentElement.classList.add('dark')
} catch (e) {}
