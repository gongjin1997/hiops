// 临时占位页：重写期间尚未完成的页面。全部页面完成后删除本文件（开发清单 P6-16）。
import { Construction } from "lucide-react";
import { msg } from "@/i18n";
import { PageState } from "@/components/States/States";

export function Placeholder() {
  return <PageState kind="notFound" title={msg.shell.states.wipTitle} description={msg.shell.states.wipBody} actions={<Construction size={20} aria-hidden />} />;
}
