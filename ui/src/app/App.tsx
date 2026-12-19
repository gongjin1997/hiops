// 全局 Provider（DESIGN.md 9.1、4.8、9.6）：组件库主题与中文语言包、服务端状态、图标默认描边。
import { App as AntApp, ConfigProvider } from "antd";
import zhCN from "antd/locale/zh_CN";
import dayjs from "dayjs";
import "dayjs/locale/zh-cn";
import { LucideProvider } from "lucide-react";
import { QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "react-router";
import { drawerConfig, modalConfig, theme } from "@/design/theme";
import { appQueryClient } from "@/lib/query";
import { router } from "./router";
import { ConfirmProvider } from "@/foundation";

dayjs.locale("zh-cn");

export function App() {
  return (
    <ConfigProvider theme={theme} locale={zhCN} button={{ autoInsertSpace: false }} modal={modalConfig} drawer={drawerConfig}>
      <AntApp component={false} message={{ top: 64, maxCount: 3 }} notification={{ placement: "topRight", top: 64 }}>
        <QueryClientProvider client={appQueryClient}>
          <LucideProvider strokeWidth={1.6} size={16}>
            <ConfirmProvider>
              <RouterProvider router={router} />
            </ConfirmProvider>
          </LucideProvider>
        </QueryClientProvider>
      </AntApp>
    </ConfigProvider>
  );
}
