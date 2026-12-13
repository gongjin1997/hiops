// 账号状态（DESIGN.md 7.17）：圆点写正常、待设密码、已锁定、已停用，后面的标签写须改密或临时密码已过期。用户列表和用户详情共用。
import { msg } from "@/i18n";
import { StatusDot, StatusTag } from "@/components/Status/Status";
import { accountDisplayStatus, accountPasswordTag, accountStatusTone, type AccountState } from "../util";
import s from "../admin.module.css";

const U = msg.admin.users;

export function AccountStatus({ account, now }: { account: AccountState; now?: number }) {
  const st = accountDisplayStatus(account, now);
  const tag = accountPasswordTag(account, now);
  return (
    <div className={s.inlineRow}>
      <StatusDot tone={accountStatusTone(st)}>{U.statuses[st] ?? st}</StatusDot>
      {tag && (
        <StatusTag tone={tag === "tempExpired" ? "error" : "warning"} icon={false}>
          {tag === "tempExpired" ? U.tempExpiredTag : U.mustChangeTag}
        </StatusTag>
      )}
    </div>
  );
}
