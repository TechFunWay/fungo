<!--
  AppForge 前端模板片段 · RegisterView.vue（注册页 + 首次使用说明默认折叠）

  这是什么：
  注册页骨架，重点演示两条口径：
  1. 同样必须 <form @submit.prevent> + type="submit"（回车可提交），
     同表单里的「使用飞牛 NAS 登录」等按钮一律 type="button"；
  2. 「首次使用说明」默认折叠（.agents/skills/mobile-ui 手机端登录/注册页一节）：
     首屏只留标题、说明入口和输入框，把长说明收进一个按钮 + v-show 的折叠块，
     默认收起、点开才占高度，手机端不至于为了一段说明把注册按钮挤出第一屏。

  复制到哪：
  <应用>/web/src/views/RegisterView.vue 可整体复制；也可以只把
  <section class="af-first-use">…</section> 这一段与对应 state / 样式搬进现有注册页。

  依赖：
  - vue + vue-router；
  - setupRequired（是否首个管理员）由应用自己的 store/bootstrap 接口给；
  - 折叠状态记到 localStorage，避免同一浏览器每次注册都重新点一次（可选，注释里给了口子）。

  验收点：
  1. 375x667：默认收起状态下，注册按钮第一屏可见；展开说明后仍可滚到按钮且不出现横向滚动；
  2. 折叠按钮是 type="button"（在 form 内，写成 type="submit" 会被门禁判多个提交按钮）；
  3. 折叠状态可键盘操作（原生 button + aria-expanded），不用 div 假装；
  4. 输入框字号 16px。
-->
<template>
  <main class="af-auth">
    <div class="af-card">
      <header class="af-head">
        <h1 class="af-title">{{ setupRequired ? '创建管理员账号' : '注册账号' }}</h1>
        <p class="af-sub">{{ setupRequired ? '本机第一个账号会自动成为管理员' : '注册后即可开始使用' }}</p>
      </header>

      <!-- 首次使用说明：默认折叠，长文案不挤占首屏 -->
      <section v-if="setupRequired" class="af-first-use">
        <button
          type="button"
          class="af-collapse-btn"
          :aria-expanded="tipOpen ? 'true' : 'false'"
          :aria-controls="'first-use-tip'"
          @click="toggleTip"
        >
          <span>首次使用说明</span>
          <svg class="af-caret" :class="{ open: tipOpen }" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
            <path stroke-linecap="round" stroke-linejoin="round" d="M19 9l-7 7-7-7" />
          </svg>
        </button>
        <div v-show="tipOpen" id="first-use-tip" class="af-tip">
          <p>第一个注册的账号会自动成为管理员，之后可以邀请家人、配置提醒渠道、管理备份。</p>
          <p>管理员账号与数据都保存在本机，不上传任何服务器；换机时用「备份与恢复」整目录迁移。</p>
        </div>
      </section>

      <form class="af-form" @submit.prevent="submit">
        <label class="af-field">
          <span class="af-label">用户名</span>
          <input v-model="username" class="af-input" type="text" name="username" autocomplete="username" placeholder="3–40 个字符" minlength="3" maxlength="40" required />
        </label>
        <label class="af-field">
          <span class="af-label">密码</span>
          <input v-model="password" class="af-input" type="password" name="new-password" autocomplete="new-password" placeholder="至少 6 位" minlength="6" required />
        </label>
        <label class="af-field">
          <span class="af-label">确认密码</span>
          <input v-model="confirm" class="af-input" type="password" name="confirm-password" autocomplete="new-password" placeholder="再输入一次" minlength="6" required />
        </label>

        <p v-if="errorText" class="af-error" role="alert">{{ errorText }}</p>
        <!-- 提交按钮只能是 type="submit"；本表单里其它按钮见上面的折叠按钮 -->
        <button type="submit" class="af-btn af-btn-primary" :disabled="loading">
          {{ loading ? '创建中…' : (setupRequired ? '创建管理员账号' : '注册') }}
        </button>
      </form>

      <footer class="af-foot">
        已有账号？<router-link class="af-link" :to="{ name: 'Login' }">去登录</router-link>
      </footer>
    </div>
  </main>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'

withDefaults(defineProps<{ setupRequired?: boolean }>(), { setupRequired: false })
const emit = defineEmits<{
  (e: 'submit', payload: { username: string; password: string }): void
}>()

const TIP_KEY = 'appforge:register:first-use-tip-open'
const username = ref('')
const password = ref('')
const confirm = ref('')
const errorText = ref('')
const loading = ref(false)
/* 默认折叠：false = 收起，长说明不占首屏 */
const tipOpen = ref(false)

onMounted(() => {
  // 记住用户上一次的展开选择；读不到就保持默认收起。
  try {
    tipOpen.value = localStorage.getItem(TIP_KEY) === '1'
  } catch {
    tipOpen.value = false
  }
})

function toggleTip() {
  tipOpen.value = !tipOpen.value
  try {
    localStorage.setItem(TIP_KEY, tipOpen.value ? '1' : '0')
  } catch {
    /* 隐私模式写不进去就算了，不影响功能 */
  }
}

function submit() {
  errorText.value = ''
  if (password.value !== confirm.value) {
    errorText.value = '两次输入的密码不一致'
    return
  }
  loading.value = true
  emit('submit', { username: username.value.trim(), password: password.value })
}

function done() { loading.value = false }
function reportFailure(message: string) {
  loading.value = false
  errorText.value = String(message || '').trim() || '注册失败，请稍后重试'
}

defineExpose({ done, reportFailure })
</script>

<style scoped>
/* 与 LoginView.vue 同一套变量与尺寸，实际项目里建议抽成全局样式，这里为可独立复制保留一份。 */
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
.af-card { width: 100%; max-width: 320px; padding: 16px; border: 1px solid var(--af-border); border-radius: 16px; background: var(--af-input); }
.af-head { text-align: center; margin-bottom: 12px; }
.af-title { margin: 0; font-size: 18px; font-weight: 700; }
.af-sub { margin: 4px 0 0; font-size: 11px; color: var(--af-muted); }
.af-first-use { margin-bottom: 10px; }
.af-collapse-btn {
  width: 100%;
  min-height: 40px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 10px;
  border: 1px solid var(--af-border);
  border-radius: 10px;
  background: transparent;
  color: var(--af-primary);
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
}
.af-caret { width: 14px; height: 14px; flex: 0 0 auto; transition: transform .18s ease; }
.af-caret.open { transform: rotate(180deg); }
.af-tip {
  margin-top: 6px;
  padding: 8px 10px;
  border: 1px solid var(--af-border);
  border-radius: 10px;
  background: rgba(37, 99, 235, .06);
  font-size: 12px;
  line-height: 1.6;
  color: var(--af-muted);
}
.af-tip p { margin: 0; }
.af-tip p + p { margin-top: 4px; }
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
  font-size: 16px;
}
.af-error { margin: 0; font-size: 12px; color: #b91c1c; overflow-wrap: anywhere; }
.af-btn { min-height: 40px; padding: 8px 12px; border: 1px solid var(--af-border); border-radius: 10px; background: var(--af-input); color: var(--af-text); font-size: 14px; font-weight: 600; cursor: pointer; }
.af-btn-primary { border-color: var(--af-primary); background: var(--af-primary); color: var(--af-on-primary); }
.af-btn:disabled { opacity: .6; cursor: progress; }
.af-foot { margin-top: 12px; text-align: center; font-size: 12px; color: var(--af-muted); }
.af-link { color: var(--af-primary); text-decoration: none; }
@media (min-width: 640px) {
  .af-card { max-width: 380px; padding: 24px; }
  .af-title { font-size: 20px; }
}
</style>
