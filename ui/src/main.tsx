import "@/lib/compat/polyfills";
// 浏览器补丁必须最先执行（DESIGN.md 1.3）
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { installTokens, preloadSiteFonts } from "@/design/tokens";
import "@/design/global.css";
import "@/design/overrides.css";
import { App } from "@/app/App";

// 令牌先写成 :root 变量，再预热首屏字体并渲染（4.2、4.8）
installTokens();
preloadSiteFonts();

createRoot(document.getElementById("root") as HTMLElement).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
