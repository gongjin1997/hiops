/// <reference types="vite/client" />
/** 构建时注入（vite.config.ts 的 define）：版本号与构建时间，帮助菜单的“版本信息”显示。 */
declare const __HIOPS_VERSION__: string;
declare const __HIOPS_BUILD_TIME__: string;
