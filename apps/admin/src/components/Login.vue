<script setup lang="ts">
import { ref } from 'vue';
import { startAuthentication } from '@simplewebauthn/browser';
import type { PasswordLoginResult, SecuritySession } from '@sedge/contracts';
import type { PasskeyAuthenticationOptions } from '../passkeys';
import { send } from '../api';
import ErrorMessage from './ErrorMessage.vue';
import Icon from './Icon.vue';
defineProps<{ entered?: boolean }>();
const emit = defineEmits<{ authenticated: [session: SecuritySession] }>();
const username = ref(''),
  password = ref(''),
  code = ref(''),
  challengeId = ref(''),
  recovery = ref(false),
  busy = ref(false),
  error = ref<unknown>(null);
async function login() {
  busy.value = true;
  error.value = null;
  try {
    const result = await send<PasswordLoginResult>('/auth/login', 'POST', {
      username: username.value,
      password: password.value,
    });
    password.value = '';
    if ('next' in result) {
      challengeId.value = result.challengeId;
      code.value = '';
    } else emit('authenticated', result);
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function mfa() {
  busy.value = true;
  error.value = null;
  try {
    const result = await send<SecuritySession>('/auth/mfa/verify', 'POST', {
      challengeId: challengeId.value,
      code: code.value.trim(),
      recovery: recovery.value,
    });
    code.value = '';
    challengeId.value = '';
    emit('authenticated', result);
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function passkey() {
  busy.value = true;
  error.value = null;
  try {
    const data = await send<PasskeyAuthenticationOptions>(
      '/auth/passkeys/options',
      'POST',
    );
    const response = await startAuthentication({ optionsJSON: data.options });
    emit(
      'authenticated',
      await send<SecuritySession>('/auth/passkeys/verify', 'POST', {
        challengeId: data.challengeId,
        response,
      }),
    );
  } catch (e) {
    error.value =
      e instanceof Error && e.name === 'NotAllowedError'
        ? new Error('通行密钥验证已取消，可以重新尝试。')
        : e;
  } finally {
    busy.value = false;
  }
}
</script>
<template>
  <form class="login-form" @submit.prevent="challengeId ? mfa() : login()">
    <div class="login-head">
      <svg class="brand-mark" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <rect x="2" y="2" width="20" height="20" rx="5" fill="#18181b" />
        <path
          d="M8 7.5h8M8 12h5.5M8 16.5h8"
          stroke="#fff"
          stroke-width="1.75"
          stroke-linecap="round"
        />
        <circle cx="16.5" cy="12" r="1.25" fill="#fff" />
      </svg>
      <h1>
        {{
          challengeId ? '验证登录' : entered ? '继续写作' : '登录 SEdgeBlog'
        }}
      </h1>
      <p>
        {{
          entered && !challengeId
            ? '会话已结束，重新登录后可继续当前编辑。'
            : '回到你的写作工作台'
        }}
      </p>
    </div>
    <ErrorMessage :error="error" />
    <template v-if="challengeId"
      ><label
        >{{ recovery ? '一次性恢复码' : '身份验证器动态口令'
        }}<input
          v-model="code"
          :autocomplete="recovery ? 'off' : 'one-time-code'"
          :inputmode="recovery ? 'text' : 'numeric'"
          required
          autofocus /></label
      ><button class="primary" :disabled="busy">
        {{ busy ? '正在验证…' : '验证并登录' }}</button
      ><button
        type="button"
        :disabled="busy"
        @click="
          recovery = !recovery;
          code = '';
        "
      >
        {{ recovery ? '使用动态口令' : '使用恢复码' }}</button
      ><button
        type="button"
        :disabled="busy"
        @click="
          challengeId = '';
          code = '';
          error = null;
        "
      >
        重新输入账号
      </button></template
    >
    <template v-else
      ><label
        >用户名<input
          v-model="username"
          autocomplete="username webauthn"
          required
          autofocus /></label
      ><label
        >密码<input
          v-model="password"
          type="password"
          autocomplete="current-password"
          required /></label
      ><button class="primary" :disabled="busy">
        {{ busy ? '正在登录…' : '登录' }}</button
      >
      <div class="login-divider">或</div>
      <button type="button" :disabled="busy" @click="passkey">
        <Icon name="key" :size="15" />使用通行密钥
      </button></template
    >
  </form>
</template>
