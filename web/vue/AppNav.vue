<!--
  Fungo 前端模板 · AppNav.vue（接口驱动的导航）

  这是什么：
  渲染 GET /api/menus 返回的菜单树。菜单该不该出现由后端算好（能力 + 模块可用性 +
  隐藏配置），前端不再写死导航数组，也不自己判断权限。
  - 有 children 的节点渲染成分组标题，不当作可点链接；
  - 叶子节点默认渲染 <a>；用 #link 插槽可换成 vue-router 的 RouterLink；
  - 当前项按 current 路径高亮；#icon 插槽可接应用自己的图标集。

  复制到哪：
  <应用>/web/src/components/AppNav.vue；
  同时把 <底座>/web/menu.js 复制到 <应用>/web/src/utils/menu.js（用于 normalizeMenus）。

  接入：
    import { normalizeMenus } from '../utils/menu.js'
    const navItems = ref([])
    navItems.value = normalizeMenus((await api.get('/menus')).data)
    <AppNav :items="navItems" :current="route.path">
      <template #link="{ item, active }">
        <RouterLink :to="item.route" :class="{ 'is-active': active }">{{ item.label }}</RouterLink>
      </template>
    </AppNav>

  依赖：
  - 只依赖 vue；
  - 同时把 <底座>/web/app-url.js 复制到 <应用>/web/src/utils/app-url.js（默认链接用它补网关前缀）；
  - CSS 变量：--af-surface --af-text --af-muted --af-border --af-primary --af-page --af-radius。

  验收点：
  1. 1280 桌面：分组标题与叶子链接层级清楚，当前项高亮；
  2. 375 手机：长菜单不横向滚动，点击热区 >=40px；
  3. items 为空时不渲染空壳导航（由应用决定显示什么空态）；
  4. 不自己判断权限：后端没返回的菜单不会出现在导航里。
-->
<template>
  <nav v-if="items.length" class="af-nav" :aria-label="ariaLabel">
    <ul class="af-nav__list">
      <li v-for="item in items" :key="item.id" class="af-nav__item">
        <template v-if="item.children && item.children.length">
          <div class="af-nav__group">
            <slot name="icon" :item="item">
              <span class="af-nav__dot" aria-hidden="true" />
            </slot>
            <span class="af-nav__group-label">{{ item.label }}</span>
          </div>
          <ul class="af-nav__children">
            <li v-for="child in item.children" :key="child.id">
              <slot name="link" :item="child" :active="isActive(child)">
                <a
                  class="af-nav__link"
                  :class="{ 'is-active': isActive(child) }"
                  :href="hrefOf(child)"
                  :aria-current="isActive(child) ? 'page' : undefined"
                >
                  <slot name="icon" :item="child">
                    <span class="af-nav__dot" aria-hidden="true" />
                  </slot>
                  <span class="af-nav__label">{{ child.label }}</span>
                </a>
              </slot>
            </li>
          </ul>
        </template>
        <template v-else>
          <slot name="link" :item="item" :active="isActive(item)">
            <a
              class="af-nav__link"
              :class="{ 'is-active': isActive(item) }"
              :href="hrefOf(item)"
              :aria-current="isActive(item) ? 'page' : undefined"
            >
              <slot name="icon" :item="item">
                <span class="af-nav__dot" aria-hidden="true" />
              </slot>
              <span class="af-nav__label">{{ item.label }}</span>
            </a>
          </slot>
        </template>
      </li>
    </ul>
  </nav>
</template>

<script setup lang="ts">
import { appHref } from '../utils/app-url.js'

export interface MenuNode {
  id: string
  label: string
  route?: string
  icon?: string
  sort?: number
  cap?: string
  module?: string
  children?: MenuNode[]
}

const props = withDefaults(defineProps<{
  /** normalizeMenus(buildMenuTree 的返回值) */
  items: MenuNode[]
  /** 当前路径，用于高亮；传 route.path 即可 */
  current?: string
  ariaLabel?: string
}>(), {
  current: '',
  ariaLabel: '主导航',
})

/** 精确命中或落在子路径上；要求路径段落边界，避免 /order 命中 /orders。 */
function isActive(item: MenuNode) {
  const route = String(item.route || '').replace(/\/+$/, '')
  if (!route || !props.current) return false
  const current = String(props.current).split('?')[0].replace(/\/+$/, '')
  return current === route || current.startsWith(route + '/')
}

/**
 * 默认 <a> 的 href：路由是应用内根路径（如 /chores），网关版必须补 /app/<包名>/ 前缀；
 * 显式传 #link 插槽时由应用自己的 RouterLink 处理，不经过这里。
 */
function hrefOf(item: MenuNode) {
  if (!item.route) return '#'
  const baseUrl = import.meta.env.BASE_URL
  return appHref(item.route, baseUrl && baseUrl !== '/' ? { base: baseUrl } : {})
}
</script>

<style scoped>
.af-nav {
  --af-surface: #fff;
  --af-text: #0f172a;
  --af-muted: #64748b;
  --af-border: #e2e8f0;
  --af-primary: #4f46e5;
  --af-page: #f1f5f9;
  --af-radius: 10px;
  min-width: 0;
  font-size: 13px;
  color: var(--af-text);
}
.af-nav__list,
.af-nav__children {
  margin: 0;
  padding: 0;
  list-style: none;
}
.af-nav__item + .af-nav__item { margin-top: 10px; }
.af-nav__group {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 6px 10px;
  color: var(--af-muted);
  font-size: 11.5px;
  font-weight: 600;
  letter-spacing: 0.02em;
}
.af-nav__group-label { overflow-wrap: anywhere; }
.af-nav__dot {
  flex: 0 0 auto;
  width: 5px;
  height: 5px;
  border-radius: 999px;
  background: color-mix(in srgb, var(--af-primary) 40%, #cbd5e1);
}
.af-nav__children { display: grid; gap: 2px; }
.af-nav__link {
  display: flex;
  align-items: center;
  gap: 8px;
  min-height: 36px;
  padding: 0 10px;
  border-radius: var(--af-radius);
  color: var(--af-text);
  text-decoration: none;
}
.af-nav__link:hover { background: var(--af-page); }
.af-nav__link.is-active {
  background: color-mix(in srgb, var(--af-primary) 10%, transparent);
  color: var(--af-primary);
  font-weight: 600;
}
.af-nav__link.is-active .af-nav__dot { background: var(--af-primary); }
.af-nav__label { overflow-wrap: anywhere; }
.af-nav__link:focus-visible {
  outline: 2px solid var(--af-primary);
  outline-offset: 2px;
}

@media (max-width: 639px) {
  .af-nav__link { min-height: 44px; }
  .af-nav__group { padding: 8px 10px; }
}
</style>
