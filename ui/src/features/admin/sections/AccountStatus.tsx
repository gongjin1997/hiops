// 账号状态（docs/design/页面设计.md 7.17）：圆点写正常、待设密码、已锁定、已停用，后面的标签写须改密或临时密码已过期。用户列表和用户详情共用。
import { msg } from "@/i18n";
import { labelOf, statusOf } from "@/lib/status";
import { accountDisplayStatus, accountPasswordTag, type AccountState } from "../util";
import s from "../admin.module.css";
import { StatusDot, StatusTag } from "@/foundation";

const U = msg.admin.users;

export function AccountStatus({ account, now }: { account: AccountState; now?: number }) {
  const st = accountDisplayStatus(account, now);
  const tag = accountPasswordTag(account, now);
  return (
    <div className={s.inlineRow}>
      <StatusDot tone={statusOf("account", st).tone}>{labelOf(U.statuses, st, "admin.accountStatus")}</StatusDot>
      {tag && (
        <StatusTag tone={tag === "tempExpired" ? "error" : "warning"} icon={false}>
          {tag === "tempExpired" ? U.tempExpiredTag : U.mustChangeTag}
        </StatusTag>
      )}
    </div>
  );
}
