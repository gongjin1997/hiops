// 选择本地文件（DESIGN.md 5.4）：页面里不写原生 <input type="file">，统一用组件库的 Upload 只取文件、不自动上传。
// 需要上传进度和断点的场景用 components/FileUpload。
import type { ReactNode, Ref } from "react";
import { Button, Flex, Typography, Upload, type ButtonProps } from "antd";
import { Upload as UploadIcon, X } from "lucide-react";
import { msg } from "@/i18n";
import { IconButton } from "../display/IconButton";

export interface FileButtonProps extends Omit<ButtonProps, "onClick" | "htmlType" | "href"> {
  /** 只接受的类型，同原生 accept，例如 ".json,application/json" */
  accept?: string;
  /** 选中一个文件后立即回调；同一个文件可以再选一次 */
  onPick: (file: File) => void;
  /** 文件框的无障碍名称（测试和读屏用），默认取按钮文字 */
  inputLabel?: string;
  /** 文件框的 id，供 Form.Item 的 htmlFor 指向 */
  inputId?: string;
  ref?: Ref<HTMLButtonElement>;
}

/** 按钮选文件：选中即回调，用于“导入”“读取文件”这类选完立刻处理的操作。 */
export function FileButton({ accept, onPick, inputLabel, inputId, disabled, loading, children, icon, ...button }: FileButtonProps) {
  const off = !!disabled || !!loading;
  const label = inputLabel ?? (typeof children === "string" ? children : undefined);
  return (
    <Upload accept={accept} disabled={off} showUploadList={false} aria-label={label} id={inputId}
      beforeUpload={file => { onPick(file); return Upload.LIST_IGNORE; }}>
      <Button {...button} disabled={disabled} loading={loading} icon={icon === undefined ? <UploadIcon size={16} aria-hidden /> : icon}>
        {children ?? msg.common.file.choose}
      </Button>
    </Upload>
  );
}

export interface FileFieldProps {
  value?: File | null;
  onChange: (file: File | undefined) => void;
  accept?: string;
  disabled?: boolean;
  /** 文件框的无障碍名称，一般与字段标签相同 */
  "aria-label"?: string;
  id?: string;
  /** 文件名后面的补充说明，例如大小限制 */
  extra?: ReactNode;
  /** 指向选择按钮，校验失败时用来聚焦 */
  ref?: Ref<HTMLButtonElement>;
}

/** 表单里的文件字段：按钮加已选文件名，可以移除；放在 Form.Item 或 Field 里。 */
export function FileField({ value, onChange, accept, disabled, id, extra, ref, ...rest }: FileFieldProps) {
  return (
    <Flex gap={8} align="center" wrap>
      <FileButton ref={ref} accept={accept} disabled={disabled} inputLabel={rest["aria-label"]} inputId={id} onPick={onChange}>
        {value ? msg.common.file.change : msg.common.file.choose}
      </FileButton>
      {value ? <>
        <Typography.Text ellipsis={{ tooltip: value.name }}>{value.name}</Typography.Text>
        <IconButton label={msg.common.file.remove} icon={<X size={16} />} disabled={disabled} onClick={() => onChange(undefined)} />
      </> : <Typography.Text type="secondary">{msg.common.file.none}</Typography.Text>}
      {extra}
    </Flex>
  );
}
