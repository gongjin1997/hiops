// 按钮与图标映射组件（DESIGN.md 4.4 & 5.1）。
import React from "react";
import {
  Activity,
  Box,
  Check,
  CheckCircle2,
  CheckSquare,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Circle,
  CircleHelp,
  Clock,
  Code2,
  Copy,
  Database,
  Download,
  Ellipsis,
  Eye,
  EyeOff,
  FileText,
  Filter,
  Folder,
  Globe,
  GripVertical,
  History,
  Home,
  Inbox,
  Info,
  Layers,
  Link2,
  Lock,
  LogOut,
  Maximize2,
  Menu,
  Pause,
  Pencil,
  Play,
  Plus,
  RefreshCw,
  Rocket,
  Search,
  Server,
  Settings,
  Shield,
  SlidersHorizontal,
  Square,
  Terminal,
  Trash2,
  TriangleAlert,
  Upload,
  User,
  Users,
  X,
  XCircle,
} from "lucide-react";

const ICON_MAP = {
  activity: Activity,
  approve: CheckSquare,
  box: Box,
  check: Check,
  "check-circle": CheckCircle2,
  "chev-down": ChevronDown,
  "chev-left": ChevronLeft,
  "chev-right": ChevronRight,
  circle: Circle,
  clock: Clock,
  close: X,
  code: Code2,
  copy: Copy,
  database: Database,
  download: Download,
  edit: Pencil,
  eye: Eye,
  "eye-off": EyeOff,
  file: FileText,
  filter: Filter,
  folder: Folder,
  globe: Globe,
  grip: GripVertical,
  help: CircleHelp,
  history: History,
  home: Home,
  inbox: Inbox,
  info: Info,
  layers: Layers,
  link: Link2,
  lock: Lock,
  logout: LogOut,
  maximize: Maximize2,
  menu: Menu,
  more: Ellipsis,
  pause: Pause,
  play: Play,
  plus: Plus,
  refresh: RefreshCw,
  rocket: Rocket,
  search: Search,
  server: Server,
  settings: Settings,
  shield: Shield,
  sliders: SlidersHorizontal,
  stop: Square,
  terminal: Terminal,
  trash: Trash2,
  upload: Upload,
  user: User,
  users: Users,
  warn: TriangleAlert,
  "x-circle": XCircle,
};

export function Icon({ name = "circle", size = 16, className = "", strokeWidth = 1.6, ...rest }) {
  const Comp = ICON_MAP[name] || Circle;
  return <Comp size={size} strokeWidth={strokeWidth} className={className} aria-hidden="true" {...rest} />;
}

export function Button({
  variant = "default", // default | primary | danger | danger-outline | text | link | icon
  size = "md", // sm | md | lg
  loading = false,
  disabled = false,
  icon,
  type = "button",
  className = "",
  children,
  ...rest
}) {
  const cls = [
    "btn",
    variant !== "default" ? variant : "",
    size !== "md" ? size : "",
    loading ? "is-loading" : "",
    className,
  ].filter(Boolean).join(" ");

  return (
    <button type={type} className={cls} disabled={disabled || loading} {...rest}>
      {loading ? <span className="spin" aria-hidden="true" /> : icon ? <Icon name={icon} size={size === "sm" ? 14 : 16} /> : null}
      {children}
    </button>
  );
}

export function IconButton({ icon, label, size = "md", className = "", ...rest }) {
  return (
    <Button
      variant="icon"
      size={size}
      aria-label={label}
      title={label}
      className={className}
      {...rest}
    >
      <Icon name={icon} size={size === "lg" ? 20 : size === "sm" ? 14 : 18} />
    </Button>
  );
}
