<script setup lang="ts">
import { ref, computed, onMounted, watch } from 'vue';
import { useRouter, useRoute } from 'vue-router';
import { api, send, session, ApiFailure } from './api';
import Login from './components/Login.vue';
import ErrorMessage from './components/ErrorMessage.vue';
import ConfirmDialog from './components/ConfirmDialog.vue';
import Icon from './components/Icon.vue';
import { confirmAction } from './confirmation';
import { pageLoadFailed } from './page-loading';
const router = useRouter(),
  route = useRoute();
const loading = ref(true),
  entered = ref(false),
  busy = ref(false),
  error = ref<unknown>(null);
const SETTINGS_PATHS = [
  '/settings',
  '/plugins',
  '/storage',
  '/backups',
  '/updates',
  '/operations',
  '/accounts',
  '/ai',
  '/security',
];
const role = computed(() => session.value?.role || '');
const isSiteManager = computed(() => ['owner', 'admin'].includes(role.value));
const isOwner = computed(() => role.value === 'owner');
const roleLabels: Record<string, string> = {
  owner: '所有者',
  admin: '管理员',
  editor: '编辑',
  author: '作者',
};
const roleLabel = computed(() => roleLabels[role.value] || '成员');
const isSettingsRoute = computed(() =>
  SETTINGS_PATHS.some((p) => route.path === p || route.path.startsWith(p + '/')),
);
const isEditorRoute = computed(() =>
  /^\/(posts|pages|links|moments|albums)\/[^/]+$/.test(route.path),
);
const avatarLetter = computed(() =>
  (session.value?.username || 'S').slice(0, 1).toUpperCase(),
);
const navGroups = [
  {
    label: '创作',
    items: [
      { to: '/posts', text: '文章', icon: 'post', match: '/posts' },
      { to: '/pages', text: '独立页面', icon: 'page', match: '/pages' },
      { to: '/moments', text: '瞬间', icon: 'moment', match: '/moments' },
      { to: '/albums', text: '相册', icon: 'album', match: '/albums' },
      { to: '/links', text: '友链', icon: 'link', match: '/links' },
      { to: '/media', text: '媒体', icon: 'media' },
    ],
  },
  {
    label: '运营',
    items: [
      { to: '/comments', text: '留言审核', icon: 'comment', nonAuthor: true },
      { to: '/reviews', text: '投稿审核', icon: 'review' },
      { to: '/analytics', text: '访问统计', icon: 'chart' },
      { to: '/feeds', text: '订阅源', icon: 'rss', manager: true },
    ],
  },
  {
    label: '站点',
    items: [
      { to: '/themes', text: '主题与外观', icon: 'theme', manager: true },
      { to: '/releases', text: '发布记录', icon: 'release', nonAuthor: true },
      { to: '/settings', text: '设置与系统', icon: 'settings', settings: true },
    ],
  },
] as const;
const visibleNav = computed(() =>
  navGroups.map((g) => ({
    label: g.label,
    items: g.items.filter((item) => {
      if ('manager' in item && item.manager && !isSiteManager.value) return false;
      if ('nonAuthor' in item && item.nonAuthor && role.value === 'author')
        return false;
      return true;
    }),
  })),
);
const settingsGroups = [
  {
    label: '常规',
    manager: true,
    items: [
      { to: '/settings', text: '站点设置', exact: true },
      { to: '/plugins', text: '扩展功能' },
      { to: '/settings/search-push', text: '搜索推送' },
    ],
  },
  {
    label: '资产与数据',
    manager: true,
    items: [
      { to: '/storage', text: '存储位置' },
      { to: '/backups', text: '备份与导出', owner: true },
    ],
  },
  {
    label: '成员与接入',
    items: [
      { to: '/accounts', text: '团队', manager: true },
      { to: '/ai', text: 'AI 连接' },
      { to: '/security', text: '账号安全' },
    ],
  },
  {
    label: '运维',
    owner: true,
    items: [
      { to: '/operations', text: '日常维护' },
      { to: '/updates', text: '系统更新' },
    ],
  },
] as const;
const visibleSettings = computed(() =>
  settingsGroups
    .filter(
      (g) =>
        (!('manager' in g && g.manager) || isSiteManager.value) &&
        (!('owner' in g && g.owner) || isOwner.value),
    )
    .map((g) => ({
      label: g.label,
      items: g.items.filter(
        (i) =>
          (!('manager' in i && i.manager) || isSiteManager.value) &&
          (!('owner' in i && i.owner) || isOwner.value),
      ),
    })),
);
// Preserve drafts while the same account reauthenticates, but never reuse another
// account's mounted pages (which can contain private cached records).
const workspaceIdentity = ref('');
watch(session, (value) => {
  if (value) {
    workspaceIdentity.value = `${value.accountId || value.username}:${value.role || ''}`;
    entered.value = true;
  }
});
async function bootstrap() {
  loading.value = true;
  error.value = null;
  try {
    session.value = await api('/admin/session');
  } catch (e) {
    if (!(e instanceof ApiFailure && e.status === 401)) error.value = e;
  } finally {
    loading.value = false;
  }
}
async function logout() {
  if (!(await confirmAction('退出当前写作会话？请先保存正在编辑的内容。')))
    return;
  busy.value = true;
  error.value = null;
  try {
    await send('/auth/logout', 'POST');
    session.value = null;
    entered.value = false;
    await router.replace('/posts');
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
onMounted(bootstrap);
function reloadWorkspace() {
  window.location.reload();
}
</script>
<template>
  <ConfirmDialog />
  <div v-if="loading" class="login-wrap" role="status">正在打开工作台…</div>
  <div v-else-if="!session" class="login-wrap">
    <Login
      :entered="entered"
      @authenticated="
        (value) => {
          session = value;
        }
      "
    />
  </div>
  <div
    v-if="entered"
    v-show="session"
    :key="workspaceIdentity"
    class="app-shell"
  >
    <a href="#main" class="skip-link">跳到主要内容</a>
    <aside class="sidebar">
      <a class="brand" href="/admin/">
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
        <span class="brand-text">SEdgeBlog<small>写作工作台</small></span>
      </a>
      <nav aria-label="工作台导航">
        <div v-for="group in visibleNav" :key="group.label" class="nav-group">
          <span class="nav-group-label">{{ group.label }}</span>
          <RouterLink
            v-for="item in group.items"
            :key="item.to"
            :to="
              'settings' in item
                ? isSiteManager
                  ? '/settings'
                  : '/security'
                : item.to
            "
            :class="{
              'is-active':
                'settings' in item
                  ? isSettingsRoute
                  : 'match' in item
                    ? route.path.startsWith(item.match)
                    : false,
            }"
            ><Icon :name="item.icon" /><span class="nav-label">{{
              item.text
            }}</span></RouterLink
          >
        </div>
      </nav>
      <div class="account">
        <span class="avatar-chip" aria-hidden="true">{{ avatarLetter }}</span>
        <div class="account-meta">
          <strong>{{ session?.username }}</strong>
          <small>{{ roleLabel }}</small>
        </div>
        <button
          class="icon-btn logout-btn"
          :disabled="busy"
          title="退出登录"
          aria-label="退出"
          @click="logout"
        >
          <Icon name="logout" :size="15" />
        </button>
      </div>
    </aside>
    <main id="main" tabindex="-1" :class="{ 'main-flush': isEditorRoute }">
      <div v-if="pageLoadFailed" class="notice warning" role="alert">
        <p>页面暂时无法打开。请先保存当前修改，再重新加载页面。</p>
        <div class="actions">
          <button type="button" @click="reloadWorkspace">重新加载页面</button>
        </div>
      </div>
      <div v-if="isEditorRoute && error" class="editor-banners">
        <ErrorMessage :error="error" />
      </div>
      <ErrorMessage v-else-if="session" :error="error" />
      <div v-if="isSettingsRoute" class="settings-shell">
        <nav class="settings-subnav" aria-label="设置与系统导航">
          <div
            v-for="group in visibleSettings"
            :key="group.label"
            class="settings-subnav-group"
          >
            <span class="settings-subnav-label">{{ group.label }}</span>
            <RouterLink
              v-for="item in group.items"
              :key="item.to"
              :to="item.to"
              :exact-active-class="
                'exact' in item ? 'router-link-active' : undefined
              "
              >{{ item.text }}</RouterLink
            >
          </div>
        </nav>
        <div class="settings-content"><RouterView /></div>
      </div>
      <RouterView v-else />
    </main>
  </div>
</template>
