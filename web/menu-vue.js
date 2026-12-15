// web/menu-vue.js：菜单能力判断的 Vue 适配（组合式 + v-can 指令）。
//
// 与 menu.js 一起复制到 <应用>/web/src/utils/，import 路径不用改。
// 用法：
//   import { installCan } from "../utils/menu-vue.js";
//   const authz = installCan(app, () => capsRef.value);   // 注册 v-can
//   <button v-can="'order:create'">新建</button>          // 没权限不显示
//   <button v-if="authz.can('order:create')">新建</button>
//
// 注意：v-can 只是界面收口，真正的越权拦截在后端 authz.Require；不要用前端判断替代接口守卫。
import { effectScope, watchEffect } from "vue";
import { can, canAll, canAny } from "./menu.js";

/**
 * 基于能力来源构造一组判断函数；getCaps 每次调用取最新值，支持异步加载后刷新。
 * @param {() => string[]} getCaps
 */
export function createCan(getCaps) {
  return {
    can: (key) => can(getCaps(), key),
    canAll: (keys) => canAll(getCaps(), keys),
    canAny: (keys) => canAny(getCaps(), keys),
  };
}

/**
 * 注册全局指令 v-can，返回判断函数集合。
 * 元素用 display 隐藏而不是移除：能力通常是异步加载的，移除后无法恢复。
 * @param {import('vue').App} app
 * @param {() => string[]} getCaps
 */
export function installCan(app, getCaps) {
  const api = createCan(getCaps);
  const scopes = new WeakMap();
  const bindings = new WeakMap();
  const apply = (el, binding) => {
    const visible = api.can(binding.value);
    el.style.display = visible ? "" : "none";
    if (visible) el.removeAttribute("aria-hidden");
    else el.setAttribute("aria-hidden", "true");
  };
  app.directive("can", {
    mounted(el, binding) {
      bindings.set(el, binding);
      // watchEffect 读取 getCaps()，把能力集合的响应式依赖收集进来：异步加载/变更后自动刷新。
      const scope = effectScope();
      scopes.set(el, scope);
      scope.run(() => {
        watchEffect(() => {
          const latest = bindings.get(el);
          if (latest) apply(el, latest);
        });
      });
    },
    updated(el, binding) {
      bindings.set(el, binding);
      apply(el, binding);
    },
    unmounted(el) {
      const scope = scopes.get(el);
      if (scope) {
        scope.stop();
        scopes.delete(el);
      }
      bindings.delete(el);
    },
  });
  return api;
}
