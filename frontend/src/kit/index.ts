/*
 * 组件底座：在脚手架的基础组件（src/components/ui）上，补齐运维平台需要的组合件。
 * 页面只从 "@/kit" 引入，不引子路径；基础组件里没有的才在这里写。
 */

// 控件
export { Button } from '@/components/ui/button'
export { Input } from '@/components/ui/input'
export { Textarea } from '@/components/ui/textarea'
export { PasswordInput } from './controls/password-input'
export { NumberInput } from './controls/number-input'
export { Checkbox, CheckboxGroup, Radio, RadioGroup, Segmented, Switch } from './controls/toggles'
export { LongValue } from './display/long-value'
export { Disclosure } from './display/disclosure'
export { DateTimePicker } from './controls/date-time'

// 选择
export { ComboInput, Select } from './select/select'
export { RemoteSelect } from './select/remote-select'
export type { CandidateLike, RemoteSelectSingleProps } from './select/remote-select'

// 表单
export { Form } from './form/form'
export type { FormInstance, Rule } from './form/form'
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
  useErrorFocus,
} from './form/containers'
export { FormNavigation, useCloseGuard, useDraftChanges, useUnsavedGuard } from './form/navigation'
export { FormEditor } from './form/editor'
export { OptionCards } from './form/choice'
export { FileButton, FileDrop, FileField } from './form/file'
export { OneTimeSecret } from './form/one-time-secret'

// 布局
export {
  LogPane,
  PaneFill,
  PaneSection,
  Panel,
  PanelColumn,
  PanelReason,
  PanelRow,
  SectionTitle,
  SplitPanel,
  SubTabs,
} from './layout/panel'

// 展示
export { IconButton } from './display/icon-button'
export { KindIcon, KindName, KindTag } from './display/kind'
export { Status, StatusBadge, StatusDot, StatusTag, Tag } from './display/status'
export {
  ActorTime,
  Bytes,
  CopyText,
  Digits,
  Duration,
  Hint,
  Mono,
  PathText,
  Person,
  Time,
} from './display/text'
export {
  DescriptionList,
  Figures,
  ObjectSummary,
  SegmentBar,
  StageBar,
  StatRow,
  StatTile,
  Trend,
  UsageBar,
} from './display/info'
export type { DescItem, SegmentPart, Figure } from './display/info'
export { Avatar, Spinner } from '@/components/ui/misc'
export { Tooltip } from '@/components/ui/tooltip'
export { type TimelineItem, Timeline } from '@/components/common/timeline'
export { Steps } from '@/components/common/steps'

// 盖层
export { Drawer, Modal } from './overlay/modal'
export { ActionMenu } from './overlay/menu'
export type { ActionDef } from './overlay/menu'
export { Popover, PopoverAnchor, PopoverContent, PopoverTrigger } from '@/components/ui/popover'

// 反馈
export { toast } from './feedback/toast'
export { FailureNotice, Notice, toldFailures, type FailureItem } from './feedback/notice'
export { errorContent, internalError } from './feedback/request-error'
export {
  BlockState,
  EmptyState,
  ErrorState,
  ForbiddenState,
  Loading,
  NoMatchState,
  PageLoading,
  PageState,
} from './feedback/states'
export { ConfirmProvider, useConfirm } from './feedback/confirm'
export type { ConfirmOptions } from './feedback/confirm'
export { NotFound, ObjectGone, pageGuard, RequirePerm } from './feedback/guard'

// 表格与工具栏
export { DataTable, LOADED } from './table/data-table'
export type { BatchAction, DataTableProps } from './table/data-table'
export { TIME_WIDTH } from './table/columns'
export type { Column } from './table/columns'
export { NameLink, RowActions } from './table/row-actions'
export type { RowActionDef } from './table/row-actions'
export { rowExpansion } from './table/expansion'
export type { Expansion } from './table/expansion'
export { Pagination } from './table/pagination'
export {
  CreateButton,
  FilterSelect,
  RefreshButton,
  SearchInput,
  Toolbar,
  UpdatedAt,
} from './toolbar/toolbar'
export type { FilterDef, MoreField, ToolbarProps } from './toolbar/toolbar'
export { rangeToQuery, TimeRangeFilter } from './toolbar/time-range'

// 导航
export { SideList } from './nav/side-list'
export type { SideGroup } from './nav/side-list'
export { SideTree } from './nav/side-tree'
export type { TreeItem } from './nav/side-tree'
export { SectionNav } from './nav/section-nav'
export { TextLink } from './nav/text-link'
export { useCloseOverlay, useOpenOverlay, useOverlayBackground } from './nav/overlay'
