# 运维平台前端

按 common-web 脚手架写的单页应用：React 19、TypeScript、Vite 7、Tailwind CSS 3、Radix。构建产物提交在 `backend/internal/web/dist`，由服务端内嵌。

```bash
npm ci --prefix frontend
HIOPS_DEV_BACKEND=http://127.0.0.1:18880 npm run dev --prefix frontend   # 开发，/api 转给这个后端
npm run lint --prefix frontend                                           # ESLint 加三个检查脚本
npm test --prefix frontend                                               # 单元和组件测试
npm run build --prefix frontend                                          # 类型检查、导航校验、构建到 backend/internal/web/dist、兼容检查
```

改完前端要重新构建，把 `backend/internal/web/dist` 和源码一起提交，再跑 `./scripts/ci --only frontend`。

| 目录 | 放什么 |
|---|---|
| `src/app` | 路由、守卫、外壳（侧栏、顶栏、手机底部导航）、组件总览 |
| `src/modules/<领域>` | 页面，按菜单分组：交付、发布、部署、资产、配置、作业、接口、监控、审计、系统、账号、登录 |
| `src/kit` | 底座：页面只从 `@/kit` 引控件。布局、表格、工具栏、选择、表单、盖层、反馈、展示 |
| `src/components/ui` | Radix 基础控件的样式封装，只给底座用 |
| `src/domain` | 跨页面的业务组件：日志、代码编辑器、图表、蜂窝图、步骤树、主机选择、文件上传 |
| `src/lib` | 请求、权限、环境、查询、时间、路由、兼容 |
| `src/i18n/zh-CN` | 全部界面文案，组件里不写中文 |
| `src/api/schema.d.ts` | 接口类型，由 `go run ./tools/genapitypes` 生成，不手改 |
| `src/styles/globals.css` | 设计令牌，浅色、深色各一套 |

## 要注意的

- 页面不用 Radix、原生控件和十六进制颜色，`npm run lint` 会拦。
- 底座的 `data-panel`、`data-split-pane`、`data-table-frame`、`data-side-label` 等标记给 `scripts/w14` 和 `scripts/check-new-console.cjs` 定位用，改名要一起改。
- 浏览器基线是 Chrome 88：不用 `:has()`、容器查询、`color-mix()`、`dvh`、独立的 `translate` 和 `scale` 属性。
- 分包规则在 `vite.config.ts`。两块互相引用时构建直接报错：这种产物能构建出来，但页面打不开。
- 设计规则见 [DESIGN.md](../DESIGN.md)，每一页见[页面设计](../docs/design/页面设计.md)，加页面和改底座的步骤见[开发指南](../docs/开发指南.md#加一个页面)。
