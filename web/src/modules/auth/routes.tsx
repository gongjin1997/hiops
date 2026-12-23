// /login（docs/design/页面设计.md 7.9）：登录、双因素、首次改密与密码过期都在这一页；不加载控制台的分块。
import { LoginPage } from "./LoginPage";

export function Component() {
  return <LoginPage />;
}
