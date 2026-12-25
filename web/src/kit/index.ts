/*
 * 组件底座：在脚手架的基础组件（src/components/ui）上，补齐运维平台需要的组合件。
 * 页面只从 "@/kit" 引入，不引子路径；基础组件里没有的才在这里写。
 */

// 控件
export { Button, buttonVariants } from '@/components/ui/button'
export type { ButtonProps } from '@/components/ui/button'
export { Input } from '@/components/ui/input'
export type { InputProps } from '@/components/ui/input'
export { Textarea } from '@/components/ui/textarea'
export { PasswordInput } from './controls/password-input'
export { NumberInput } from './controls/number-input'
export type { NumberInputProps } from './controls/number-input'
export { Checkbox, CheckboxGroup, Radio, RadioGroup, Segmented, Switch } from './controls/toggles'
export type { ChoiceOption } from './controls/toggles'
export { LongValue } from './display/long-value'
export { Disclosure } from './display/disclosure'
export { DateTimePicker, parseDateTime } from './controls/date-time'
export { DisabledContext, useDisabled } from './controls/disabled'

// 选择
export { ComboInput, Select, textOf } from './select/select'
export type { Option, OptionGroup, Options, SelectProps } from './select/select'
export { RemoteSelect } from './select/remote-select'
export type { CandidateLike, CandidatePage, RemoteSelectProps } from './select/remote-select'
export { ObjectPicker } from './select/object-picker'
export type { ObjectPickerProps } from './select/object-picker'
export { PickList } from './select/pick-list'
export type { PickItem, PickListProps } from './select/pick-list'

// 表单
export { FieldGrid, Form, ItemShell } from './form/form'
export type { FormInstance, FormItemProps, FormProps, Rule } from './form/form'
export {
  AsideSection,
  Field,
  FormActions,
  FormColumns,
  FormDrawer,
  FormGroup,
  FormLock,
  FormModal,
  FormPage,
  FormSection,
  NumberedSteps,
  ReasonModal,
  SettingsForm,
  useCloseGuard,
  useErrorFocus,
  useUnsavedGuard,
} from './form/containers'
export type { FormPageProps } from './form/containers'
export { FormEditor } from './form/editor'
export type { FormEditorProps } from './form/editor'
export { CheckList, OptionCards } from './form/choice'
export type { CheckOption, OptionCard } from './form/choice'
export { FileButton, FileDrop, FileField } from './form/file'
export type { FileButtonProps, FileFieldProps } from './form/file'
export { OneTimeSecret } from './form/one-time-secret'

// 布局
export {
  LogPane,
  PaneFill,
  PaneSection,
  Panel,
  PanelColumn,
  PanelRow,
  SectionTitle,
  SplitPanel,
  SubTabs,
  TabStrip,
} from './layout/panel'
export type { PanelProps, PanelTab, SplitPanelProps } from './layout/panel'

// 展示
export { IconButton } from './display/icon-button'
export type { IconButtonProps } from './display/icon-button'
export { KindIcon, KindName, KindTag } from './display/kind'
export { Status, StatusBadge, StatusDot, StatusTag, Tag, ToneDot } from './display/status'
export {
  Bytes,
  CopyButton,
  CopyText,
  Duration,
  Hint,
  Mono,
  PathText,
  Person,
  Text,
  Time,
} from './display/text'
export {
  DescriptionList,
  ObjectSummary,
  SegmentBar,
  StageBar,
  StatRow,
  StatTile,
  Trend,
  UsageBar,
} from './display/info'
export type { DescItem, DescriptionListProps, SegmentPart } from './display/info'
export { Skeleton, Spinner } from '@/components/ui/misc'
export { Tooltip } from '@/components/ui/tooltip'
export { type TimelineItem, Timeline } from '@/components/common/timeline'
export { Steps } from '@/components/common/steps'

// 盖层
export { Drawer, Modal } from './overlay/modal'
export type { DrawerProps, ModalProps } from './overlay/modal'
export { ActionMenu } from './overlay/menu'
export type { ActionDef } from './overlay/menu'
export { Popover, PopoverAnchor, PopoverContent, PopoverTrigger } from '@/components/ui/popover'

// 反馈
export { toast } from './feedback/toast'
export { Notice } from './feedback/notice'
export type { NoticeProps, NoticeType } from './feedback/notice'
export { errorContent, internalError, renderErrorText } from './feedback/request-error'
export {
  BlockState,
  EmptyState,
  ErrorState,
  ForbiddenState,
  Loading,
  NoMatchState,
  PageLoading,
  PageState,
  RouteLoading,
} from './feedback/states'
export type { PageStateKind } from './feedback/states'
export { ConfirmProvider, useConfirm, useExecConfirm } from './feedback/confirm'
export type { ConfirmOptions, ExecConfirmOptions } from './feedback/confirm'
export { NotFound, ObjectGone, RequirePerm } from './feedback/guard'

// 表格与工具栏
export { DataTable, LOADED } from './table/data-table'
export type { BatchAction, DataTableProps, QueryLike } from './table/data-table'
export { TIME_WIDTH } from './table/columns'
export type { Column } from './table/columns'
export type { Density } from './table/prefs'
export { NameLink, RowActionButton, RowActions } from './table/row-actions'
export type { RowActionDef } from './table/row-actions'
export { rowExpansion } from './table/expansion'
export type { Expansion } from './table/expansion'
export { Pagination } from './table/pagination'
export { FilterSelect, RefreshButton, SearchInput, Toolbar, UpdatedAt } from './toolbar/toolbar'
export type { FilterDef, MoreField, ToolbarProps } from './toolbar/toolbar'
export { rangeToQuery, TimeRangeFilter } from './toolbar/time-range'
export type { RangeKey } from './toolbar/time-range'

// 导航
export { SideList } from './nav/side-list'
export type { SideGroup, SideItem, SideListProps } from './nav/side-list'
export { SideTree } from './nav/side-tree'
export type { TreeItem } from './nav/side-tree'
export { SectionNav } from './nav/section-nav'
export type { SectionNavItem } from './nav/section-nav'
export { useCloseOverlay, useOpenOverlay, useOverlayBackground } from './nav/overlay'
