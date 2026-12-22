// 前端底座（DESIGN.md 5）：组件库 antd 6 是唯一的组件库，页面直接用它的组件。
// 这里只放组件库没有的组合件，全部由 antd 组件加设计令牌拼成；页面只从 "@/foundation" 引入，不引入子路径。

// 布局：卡片、并排、分栏、页签
export { LogPane, Panel, PanelRow, PanelColumn, PaneFill, PaneSection, SplitPanel, SectionTitle, SubTabs, tabItems } from "./layout/Panel";
export type { PanelProps, PanelTab, SplitPanelProps } from "./layout/Panel";

// 展示：按钮、状态、文本、描述列表、统计卡、进度
export { IconButton } from "./display/IconButton";
export type { IconButtonProps } from "./display/IconButton";
export { Status, StatusBadge, StatusDot, StatusTag } from "./display/Status";
export { Bytes, CopyText, Duration, Mono, PathText, Person, Time } from "./display/Display";
export { DescriptionList, Hint, ObjectSummary, SegmentBar, StageBar, StatRow, StatTile, Trend } from "./display/Info";
export type { DescItem, DescriptionListProps, SegmentPart } from "./display/Info";

// 反馈：提示条、请求错误、状态页、确认、权限守卫
export { Notice } from "./feedback/Notice";
export type { NoticeProps, NoticeType } from "./feedback/Notice";
export { internalError, renderErrorText } from "./feedback/RequestError";
export { BlockState, EmptyState, ErrorState, ForbiddenState, NoMatchState, PageLoading, PageState } from "./feedback/States";
export type { PageStateKind } from "./feedback/States";
export { ConfirmProvider, useConfirm } from "./feedback/Confirm";
export type { ConfirmOptions } from "./feedback/Confirm";
export { useExecConfirm, withConfirm } from "./feedback/ExecConfirm";
export type { ExecConfirmOptions } from "./feedback/ExecConfirm";
export { NotFound, ObjectGone, RequirePerm } from "./feedback/Guard";

// 表单：三种容器、离开确认、一次性凭证、选项卡片、勾选列表
export { AsideSection, Field, FormActions, FormColumns, FormDrawer, FormLock, FormModal, FormGroup, FormPage, FormSection, NumberedSteps, ReasonModal, SettingsForm, useCloseGuard, useErrorFocus, useUnsavedGuard } from "./form/Forms";
export type { FormPageProps } from "./form/Forms";
export { OneTimeSecret } from "./form/OneTimeSecret";
export { FileButton, FileField } from "./form/File";
export type { FileButtonProps, FileFieldProps } from "./form/File";
export { CheckList, OptionCards } from "./form/Choice";
export type { CheckOption, OptionCard } from "./form/Choice";

// 选择器：远程下拉、对象选择器、列表点选
export { RemoteSelect } from "./select/RemoteSelect";
export type { CandidateLike, CandidatePage, RemoteSelectProps } from "./select/RemoteSelect";
export { ObjectPicker } from "./select/ObjectPicker";
export type { ObjectPickerProps } from "./select/ObjectPicker";
export { PickList } from "./select/PickList";
export type { PickItem, PickListProps } from "./select/PickList";

// 表格与工具栏
export { DataTable, LOADED } from "./table/DataTable";
export type { BatchAction, DataTableProps, QueryLike } from "./table/DataTable";
export { TIME_WIDTH } from "./table/columns";
export type { Column } from "./table/columns";
export type { Density } from "./table/prefs";
export { NameLink, RowActionButton, RowActions, actionMenuItems } from "./table/RowActions";
export { rowExpansion } from "./table/rowExpansion";
export type { RowActionDef } from "./table/RowActions";
export { FilterSelect, RefreshButton, SearchInput, Toolbar, UpdatedAt } from "./toolbar/Toolbar";
export type { FilterDef, MoreField, ToolbarProps } from "./toolbar/Toolbar";
export { TimeRangeFilter, rangeToQuery } from "./toolbar/TimeRange";
export type { RangeKey } from "./toolbar/TimeRange";

// 侧栏：列表、树、分区导航
export { SideList } from "./nav/SideList";
export type { SideGroup, SideItem, SideListProps } from "./nav/SideList";
export { SideTree } from "./nav/SideTree";
export type { TreeItem } from "./nav/SideTree";
export { SectionNav } from "./nav/SectionNav";
export type { SectionNavItem } from "./nav/SectionNav";
// 盖在页面上的地址：有地址的对话框和抽屉
export { useCloseOverlay, useOpenOverlay, useOverlayBackground } from "./nav/overlay";
