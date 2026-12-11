<!--
  AppForge 前端模板 · LoginView.vue（登录页）

  这是什么：
  家族统一登录页骨架，把两条硬约束做成模板里改不掉的写法：
  1. 登录按钮必须能被回车触发（2026-11-30 用户明确，全部应用）：
     用原生 <form @submit.prevent="submit"> + 按钮 type="submit"，
     靠浏览器原生行为提交；**不要**改成监听 keydown 判 Enter，也不要 type="button" + 手写 click
     （输入法组合态、软键盘 key 为空这些情况都会漏）。
  2. 同一表单里的其他按钮（如「使用飞牛 NAS 登录」）必须 type="button"，
     否则会被当成提交按钮，点一下就整表单提交。
  这两条由 scripts/check-web-conventions.mjs 门禁扫描，写错 CI 直接红。

  复制到哪：
  <应用>/web/src/views/LoginView.vue，把 login() 换成自己的 store/接口调用，
  跳转目标换成自己的首页路由。样式是组件内 scoped CSS，不依赖 Tailwind 也能跑。

  依赖：
  - vue + vue-router（route.query.redirect）；
  - 提示用组件自带内联错误条（不用原生 alert）；接入 Toast 时把 errorText 换成 toast.error；
  - CSS 变量：--af-input --af-text --af-muted --af-border --af-primary --af-on-primary --af-page。

  验收点（父仓库 mobile-login-compact.md + mobile-ui 技能）：
  1. 375x667：卡片整体紧凑、首屏垂直居中，卡片最大宽约 320px、内边距 16px、
     标题 text-lg 档、字段间距 12px、输入框约 36-40px 高、主按钮约 40px 高；
  2. 输入框字号必须 16px（低于 16px iOS 聚焦会放大整页，实测「输密码一直闪屏」）；
  3. 光标在用户名框、密码框分别按一次回车，都要能提交（无头浏览器验收两遍）；
  4. 无横向滚动（scrollWidth <= clientWidth）；1280 桌面下卡片不被拉成一条。
-->
<template>
  <main class="af-auth">
    <div class="af-card">
      <header class="af-head">
        <div v-if="logoText" class="af-mark" aria-hidden="true">{{ logoText }}</div>
        <h1 class="af-title">{{ appDisplayName }}</h1>
        <p class="af-sub">{{ subtitle }}</p>
      </header>

      <!-- 原生 form：回车提交与软键盘「前往」都走 submit，不要另写 keydown -->
      <form class="af-form" autocomplete="on" @submit.prevent="submit">
        <label class="af-field">
          <span class="af-label">用户名</span>
          <input
            v-model="username"
            class="af-input"
            type="text"
            name="username"
            autocomplete="username"
            placeholder="请输入用户名"
            maxlength="40"
            required
            autofocus
          />
        </label>
        <label class="af-field">
          <span class="af-label">密码</span>
          <input
            v-model="password"
            class="af-input"
            type="password"
            name="password"
            autocomplete="current-password"
            placeholder="请输入密码"
            required
          />
        </label>

        <p v-if="errorText" class="af-error" role="alert">{{ errorText }}</p>

        <button type="submit" class="af-btn af-btn-primary" :disabled="loading">
          {{ loading ? '登录中…' : '登录' }}
        </button>

        <!-- 同表单内的其它按钮一律 type="button"，否则会被当成提交按钮 -->
        <button
          v-if="showFnOSLogin"
          type="button"
          class="af-btn"
          :disabled="loading"
          @click="emit('fnos')"
        >使用飞牛 NAS 登录</button>
      </form>

      <footer class="af-foot">
        <router-link v-if="showRegister" class="af-link" :to="{ name: 'Register' }">还没有账号？立即注册</router-link>
        <router-link v-if="showForgot" class="af-link" :to="{ name: 'ForgotPassword' }">忘记密码？</router-link>
      </footer>
    </div>
  </main>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

const props = withDefaults(defineProps<{
  appDisplayName?: string
  subtitle?: string
  /** 首字母 / 图标位文本，空则不渲染 */
  logoText?: string
  /** 由应用判断：飞牛网关域或已配置飞牛登录入口时才显示 */
  showFnOSLogin?: boolean
  showRegister?: boolean
  showForgot?: boolean
}>(), {
  appDisplayName: '应用名称',
  subtitle: '一句话说明这个应用做什么',
  logoText: '',
  showFnOSLogin: false,
  showRegister: true,
  showForgot: false,
})

const emit = defineEmits<{
  /** 表单提交（含回车）：调用方去登录，失败时用 reportFailure 回填中文提示 */
  (e: 'submit', payload: { username: string; password: string }): void
  (e: 'fnos'): void
}>()

const router = useRouter()
const route = useRoute()
const username = ref('')
const password = ref('')
const errorText = ref('')
const loading = ref(false)

function submit() {
  errorText.value = ''
  loading.value = true
  emit('submit', { username: username.value.trim(), password: password.value })
}

/** 登录成功由调用方调用：按 redirect 查询参数回原页，默认回首页。 */
function done(target = '/') {
  loading.value = false
  const redirect = typeof route.query.redirect === 'string' && route.query.redirect.startsWith('/') ? route.query.redirect : target
  router.replace(redirect)
}

/** 登录失败：只接受中文可操作提示，不许把 fetch/后端原始错误直接甩到界面上。 */
function reportFailure(message: string) {
  loading.value = false
  errorText.value = String(message || '').trim() || '登录失败，请稍后重试'
}

defineExpose({ done, reportFailure })
</script>

<style scoped>
.af-auth {
  --af-page: #f6f7fb;
  --af-input: #fff;
  --af-text: #1f2937;
  --af-muted: #6b7280;
  --af-border: #e5e7eb;
  --af-primary: #2563eb;
  --af-on-primary: #fff;
  min-height: 100dvh;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
  background: var(--af-page);
  color: var(--af-text);
}
.af-card {
  width: 100%;
  max-width: 320px;
  padding: 16px;
  border: 1px solid var(--af-border);
  border-radius: 16px;
  background: var(--af-input);
  box-shadow: 0 12px 32px rgba(15, 23, 42, .08);
}
.af-head { text-align: center; margin-bottom: 14px; }
.af-mark {
  width: 40px;
  height: 40px;
  margin: 0 auto 8px;
  border-radius: 12px;
  display: grid;
  place-items: center;
  background: var(--af-primary);
  color: var(--af-on-primary);
  font-size: 16px;
  font-weight: 800;
}
.af-title { margin: 0; font-size: 18px; font-weight: 700; }
.af-sub { margin: 4px 0 0; font-size: 11px; line-height: 1.45; color: var(--af-muted); }
.af-form { display: grid; gap: 12px; }
.af-field { display: grid; gap: 6px; }
.af-label { font-size: 12px; font-weight: 600; color: var(--af-muted); }
.af-input {
  width: 100%;
  min-height: 40px;
  padding: 8px 12px;
  border: 1px solid var(--af-border);
  border-radius: 10px;
  background: var(--af-input);
  color: var(--af-text);
  /* 16px 是硬下限：iOS/WebView 聚焦时若小于 16px 会整页放大（实测「输入闪屏」） */
  font-size: 16px;
  line-height: 1.4;
}
.af-input:focus { outline: none; border-color: var(--af-primary); box-shadow: 0 0 0 3px rgba(37, 99, 235, .15); }
.af-error { margin: 0; font-size: 12px; color: #b91c1c; overflow-wrap: anywhere; }
.af-btn {
  min-height: 40px;
  padding: 8px 12px;
  border: 1px solid var(--af-border);
  border-radius: 10px;
  background: var(--af-input);
  color: var(--af-text);
  font-size: 14px;
  font-weight: 600;
  cursor: pointer;
}
.af-btn-primary { border-color: var(--af-primary); background: var(--af-primary); color: var(--af-on-primary); }
.af-btn:disabled { opacity: .6; cursor: progress; }
.af-foot { display: flex; flex-direction: column; gap: 6px; align-items: center; margin-top: 12px; }
.af-link { font-size: 12px; color: var(--af-primary); text-decoration: none; }
@media (min-width: 640px) {
  .af-auth { padding: 24px; }
  .af-card { max-width: 380px; padding: 24px; }
  .af-title { font-size: 20px; }
  .af-btn { font-size: 15px; }
}
</style>
