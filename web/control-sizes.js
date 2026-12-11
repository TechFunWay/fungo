/**
 * AppForge 控件尺寸常量表（无框架、零依赖）。
 *
 * 把技能 .agents/skills/mobile-ui/SKILL.md 里「手机端一切控件一律紧凑」（2026-11-28 定调）
 * 的口径变成可 import、可断言的数据：模板从这里取类名，门禁脚本 scripts/check-web-conventions.mjs
 * 从这里取阈值，避免「规范写在一处、数字抄在十处、各自漂移」。
 *
 * 三条不许违反的下限（跟紧凑同等优先级，紧凑到不了就用 ::after 外扩热区解决）：
 * - 输入框字号 >= 16px：iOS/WebView 聚焦会自动放大整页（实测闪屏反馈两轮）；
 * - 纯图标按钮热区 >= 40px；
 * - 底部导航项热区 >= 44px。
 *
 * 口径是「手机优先写基类、桌面用 sm: 放大」，不是反过来：
 * 反着写（基类桌面值 + 媒体查询缩小）在 Tailwind 里必然让手机端偏大。
 */

/** Tailwind 默认间距单位 = 0.25rem；按 1rem = 16px 折算成 px，与 375 宽实测一致。 */
export const TW_SPACING_UNIT_PX = 4;

/** 输入框字号下限（px），低于它 iOS 聚焦会放大整页。 */
export const MIN_INPUT_FONT_PX = 16;

/** 纯图标按钮最小触控热区（px）。 */
export const MIN_ICON_TOUCH_PX = 40;

/** 底部导航项最小触控热区（px）。 */
export const MIN_NAV_TOUCH_PX = 44;

/** 正文字号下限（px）：紧凑不等于牺牲可读性。 */
export const MIN_READABLE_FONT_PX = 11;

/** 会被门禁判成「小字号」的原子类（不含 sm: 等桌面变体）。 */
export const SMALL_FONT_CLASSES = Object.freeze(["text-xs", "text-sm", "text-[10px]", "text-[11px]", "text-[12px]", "text-[13px]", "text-[14px]", "text-[15px]"]);

/**
 * 控件尺寸表。每一项：
 * - mobile：手机端类名（写进模板基类）；
 * - desktop：桌面端补的 sm: 类名（写在 mobile 之后）；
 * - heightPx：该档实测/目标高度，供断言与文档对照；
 * - minTouchPx：该项触控热区下限（0 表示无硬性下限）。
 */
export const CONTROL_SIZES = Object.freeze({
  /** 主按钮（保存 / 确认 / 提交）。 */
  button: {
    mobile: "px-3 py-2 rounded-lg text-[13px]",
    desktop: "sm:px-4 sm:py-2.5 sm:rounded-xl sm:text-sm",
    heightPx: { mobile: 34, desktop: 40 },
    minTouchPx: MIN_ICON_TOUCH_PX,
  },
  /** 列表行内小按钮（编辑 / 删除）。 */
  buttonInline: {
    mobile: "px-2 py-1 text-xs",
    desktop: "sm:px-3 sm:py-2",
    heightPx: { mobile: 27, desktop: 34 },
    minTouchPx: 0,
    note: "行内小按钮允许视觉高度小于 40px，但可点区域要靠 py 或 ::after 外扩补足。",
  },
  /** 图标按钮（关闭、更多、返回）。 */
  buttonIcon: {
    mobile: "size-10 rounded-lg",
    desktop: "sm:size-11",
    heightPx: { mobile: 40, desktop: 44 },
    minTouchPx: MIN_ICON_TOUCH_PX,
  },
  /** 输入框 / 下拉 / 日期时间选择。字号硬下限 16px，不许为紧凑违反。 */
  input: {
    mobile: "px-3 py-2 rounded-lg text-base",
    desktop: "sm:px-4 sm:py-2.5 sm:rounded-xl sm:text-sm",
    heightPx: { mobile: 38, desktop: 42 },
    minTouchPx: MIN_ICON_TOUCH_PX,
    fontPx: { mobile: MIN_INPUT_FONT_PX, desktop: 14 },
  },
  /** 卡片 / 面板。 */
  card: {
    mobile: "p-3 rounded-xl",
    desktop: "sm:p-4 sm:rounded-2xl",
    heightPx: { mobile: 0, desktop: 0 },
    minTouchPx: 0,
  },
  /** 列表行。 */
  listRow: {
    mobile: "px-2.5 py-2",
    desktop: "sm:px-4 sm:py-3",
    heightPx: { mobile: 40, desktop: 52 },
    minTouchPx: 0,
  },
  /** 列表容器与条目间距（条目必须是独立卡片，不许 divide-y 串成一片）。 */
  listContainer: {
    mobile: "p-2 space-y-1.5",
    desktop: "",
    heightPx: { mobile: 0, desktop: 0 },
    minTouchPx: 0,
  },
  /** 页头：标题 + 说明。 */
  pageHeader: {
    mobile: "text-base",
    desktop: "sm:text-xl",
    heightPx: { mobile: 44, desktop: 64 },
    minTouchPx: 0,
  },
  /** 页头说明文字。 */
  pageHeaderHint: {
    mobile: "text-[11px]",
    desktop: "sm:text-sm",
    heightPx: { mobile: 0, desktop: 0 },
    minTouchPx: 0,
  },
  /** 底部导航项。 */
  bottomNav: {
    mobile: "min-h-11 py-1 text-[10px]",
    desktop: "sm:min-h-14 sm:py-2 sm:text-[11px]",
    heightPx: { mobile: 44, desktop: 56 },
    minTouchPx: MIN_NAV_TOUCH_PX,
  },
  /** 徽标 / 胶囊。 */
  badge: {
    mobile: "text-[11px] px-2 py-0.5",
    desktop: "sm:text-xs sm:px-2.5 sm:py-1",
    heightPx: { mobile: 22, desktop: 26 },
    minTouchPx: 0,
  },
  /** 页面纵向堆叠。 */
  pageStack: {
    mobile: "space-y-3",
    desktop: "sm:space-y-6",
    heightPx: { mobile: 0, desktop: 0 },
    minTouchPx: 0,
  },
  /** 主内容区内边距。 */
  mainPadding: {
    mobile: "p-2.5",
    desktop: "sm:p-6 xl:p-8",
    heightPx: { mobile: 0, desktop: 0 },
    minTouchPx: 0,
  },
  /** 顶栏。 */
  topBar: {
    mobile: "h-11 rounded-xl",
    desktop: "sm:h-16 sm:rounded-2xl",
    heightPx: { mobile: 44, desktop: 64 },
    minTouchPx: 0,
  },
  /** 弹窗：一屏装下是硬要求（375x667 内不出弹窗内滚动条）。 */
  dialog: {
    mobile: "w-full max-w-[320px] rounded-t-2xl p-4",
    desktop: "sm:mx-4 sm:rounded-2xl sm:p-6",
    maxHeightDvh: 92,
    idealMaxHeightDvh: 80,
    minTouchPx: 0,
  },
});

/** 支持作者赞赏弹窗定稿尺寸（2026-12-09，见 .agents/memory/support-modal-one-screen.md）。 */
export const SUPPORT_MODAL = Object.freeze({
  /** 横幅按钮文案：只写这四个字，不写「随心支持」「赞赏」等。 */
  bannerText: "支持作者",
  title: "你觉得它值多少？",
  description: "按你认可的价值支持，不支持也不影响使用，全凭自愿。",
  counterNote: "已支付可点「已支持」发送一次匿名计数（与支付记录无关）",
  qrSizePx: 200,
  maxWidthClass: "max-w-[320px]",
  cancelText: "暂不支持",
  confirmText: "已支持",
});

/** 取某个控件的类名（mobile / desktop 两档），未知控件返回空串，模板里不至于抛错。 */
export function controlClass(name, breakpoint = "mobile") {
  const item = CONTROL_SIZES[name];
  if (!item) return "";
  const value = item[breakpoint];
  return typeof value === "string" ? value : "";
}

/**
 * 把 Tailwind 尺寸类折算成 px，供门禁脚本判断「热区够不够」；判不出来返回 null（不报）。
 * 支持 size- / w- / h- / min-w- / min-h- 的默认刻度与任意值（size-[44px]、min-h-[2.75rem]）。
 */
export function classToPx(className) {
  const text = String(className ?? "").trim();
  if (!text) return null;
  const arbitrary = /^(?:size|min-h|min-w|h|w)-\[([0-9.]+)(px|rem)\]$/.exec(text);
  if (arbitrary) {
    const value = Number(arbitrary[1]);
    if (!Number.isFinite(value)) return null;
    return arbitrary[2] === "rem" ? Math.round(value * 16 * 100) / 100 : Math.round(value * 100) / 100;
  }
  const scale = /^(?:size|min-h|min-w|h|w)-([0-9]+(?:\.[0-9]+)?)$/.exec(text);
  if (scale) return Math.round(Number(scale[1]) * TW_SPACING_UNIT_PX * 100) / 100;
  if (/^(?:size|min-h|min-w|h|w)-full$/.test(text)) return Number.POSITIVE_INFINITY;
  return null;
}

export default CONTROL_SIZES;
