import test from "node:test";
import assert from "node:assert/strict";
import {
  CONTROL_SIZES,
  MIN_ICON_TOUCH_PX,
  MIN_INPUT_FONT_PX,
  MIN_NAV_TOUCH_PX,
  MIN_READABLE_FONT_PX,
  SMALL_FONT_CLASSES,
  SUPPORT_MODAL,
  TW_SPACING_UNIT_PX,
  classToPx,
  controlClass,
} from "./control-sizes.js";

test("三条不许缩的下限写进常量表", () => {
  assert.equal(MIN_INPUT_FONT_PX, 16);
  assert.equal(MIN_ICON_TOUCH_PX, 40);
  assert.equal(MIN_NAV_TOUCH_PX, 44);
  assert.equal(MIN_READABLE_FONT_PX, 11);
  assert.equal(TW_SPACING_UNIT_PX, 4);
});

test("每个控件都给出手机与桌面两档，手机端是基类", () => {
  for (const [name, item] of Object.entries(CONTROL_SIZES)) {
    assert.equal(typeof item.mobile, "string", name + " 缺手机档");
    assert.equal(typeof item.desktop, "string", name + " 缺桌面档");
    assert.ok(item.mobile.length > 0, name + " 手机档不能为空");
    // 桌面档一律用 sm:/xl: 变体放大，禁止写裸类名（那样会把手机端一起放大）。
    for (const cls of item.desktop.split(/\s+/).filter(Boolean)) {
      assert.match(cls, /^(sm|md|lg|xl):/, name + " 桌面档必须是变体类：" + cls);
    }
    // 手机档里不许出现变体类（出现就说明写反了）。
    for (const cls of item.mobile.split(/\s+/).filter(Boolean)) {
      assert.doesNotMatch(cls, /:/, name + " 手机档不许出现变体类：" + cls);
    }
    assert.equal(typeof item.minTouchPx, "number", name + " 缺热区下限");
  }
});

test("输入框手机档字号必须是 text-base（16px），不许为紧凑缩小", () => {
  assert.match(CONTROL_SIZES.input.mobile, /(^|\s)text-base(\s|$)/);
  assert.equal(CONTROL_SIZES.input.fontPx.mobile, MIN_INPUT_FONT_PX);
  assert.doesNotMatch(CONTROL_SIZES.input.mobile, /text-(xs|sm)/);
});

test("图标按钮与底栏档位的热区达标", () => {
  assert.equal(classToPx(controlClass("buttonIcon", "mobile").split(/\s+/)[0]), MIN_ICON_TOUCH_PX);
  assert.match(CONTROL_SIZES.bottomNav.mobile, /min-h-11/);
  assert.equal(classToPx("min-h-11".replace("min-h-", "size-")), 44);
  assert.equal(CONTROL_SIZES.bottomNav.minTouchPx, MIN_NAV_TOUCH_PX);
});

test("小字号类清单覆盖 text-xs / text-sm / 12–15px 任意值", () => {
  for (const cls of ["text-xs", "text-sm", "text-[12px]", "text-[13px]", "text-[14px]", "text-[15px]"]) {
    assert.ok(SMALL_FONT_CLASSES.includes(cls), cls);
  }
  assert.ok(!SMALL_FONT_CLASSES.includes("text-base"));
  assert.ok(!SMALL_FONT_CLASSES.includes("text-[16px]"));
});

test("classToPx 只认尺寸类，其它返回 null（判不出来就不报，避免误伤）", () => {
  assert.equal(classToPx("size-10"), 40);
  assert.equal(classToPx("size-9"), 36);
  assert.equal(classToPx("size-10.5"), 42);
  assert.equal(classToPx("size-[44px]"), 44);
  assert.equal(classToPx("size-[2.75rem]"), 44);
  assert.equal(classToPx("min-h-11"), 44, "min-h 也要折算");
  assert.equal(classToPx("px-3"), null, "内边距不是尺寸类");
  assert.equal(classToPx("size-full"), Number.POSITIVE_INFINITY);
  assert.equal(classToPx("px-3"), null);
  assert.equal(classToPx(""), null);
  assert.equal(classToPx(undefined), null);
});

test("controlClass 对未知控件与档位返回空串", () => {
  assert.equal(controlClass("不存在的控件"), "");
  assert.equal(controlClass("input", "没有这一档"), "");
});

test("支持作者弹窗用 2026-12-09 定稿文案与尺寸", () => {
  assert.equal(SUPPORT_MODAL.bannerText, "支持作者");
  assert.equal(SUPPORT_MODAL.title, "你觉得它值多少？");
  assert.equal(SUPPORT_MODAL.description, "按你认可的价值支持，不支持也不影响使用，全凭自愿。");
  assert.equal(SUPPORT_MODAL.counterNote, "已支付可点「已支持」发送一次匿名计数（与支付记录无关）");
  assert.equal(SUPPORT_MODAL.qrSizePx, 200);
  assert.equal(SUPPORT_MODAL.maxWidthClass, "max-w-[320px]");
  assert.equal(CONTROL_SIZES.dialog.maxHeightDvh, 92);
  // 不许出现「随心支持」这类淡化价值的措辞。
  assert.doesNotMatch(JSON.stringify(SUPPORT_MODAL), /随心|求赞赏|请打赏/);
});
