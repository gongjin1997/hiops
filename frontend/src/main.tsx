import '@/lib/compat/polyfills'
// 浏览器补丁必须最先执行
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import '@fontsource-variable/figtree'
import '@fontsource-variable/noto-sans-sc'
import '@/styles/globals.css'
import { App } from '@/app/App'
import { watchTheme } from '@/lib/theme'

watchTheme()

createRoot(document.getElementById('root') as HTMLElement).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
