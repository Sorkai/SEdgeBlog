<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import type {
  UpdateRun,
  UpdateStatus,
} from '../../../../packages/contracts/src/updates';
import { api, send, session, dateText } from '../api';
import { confirmAction } from '../confirmation';
import ErrorMessage from '../components/ErrorMessage.vue';

const state = ref<UpdateStatus | null>(null);
const error = ref<unknown>(null);
const busy = ref(false);
const message = ref('');
const polling = ref<ReturnType<typeof setInterval>>();
let pollingInFlight = false;
let disposed = false;
let pollFailures = 0;
const MAX_POLL_FAILURES = 40;
const owner = computed(() => session.value?.role === 'owner');
const run = computed(() => state.value?.run ?? null);
const running = computed(
  () =>
    !!run.value &&
    !['idle', 'succeeded', 'rolled_back', 'failed'].includes(run.value.state),
);

async function load(silentDuringRestart = false) {
  try {
    state.value = await api<UpdateStatus>('/admin/updates/status');
    error.value = null;
    pollFailures = 0;
    if (silentDuringRestart && !running.value) {
      message.value = '';
    }
  } catch (e) {
    const status =
      typeof e === 'object' && e !== null && 'status' in e
        ? Number((e as { status: unknown }).status)
        : 0;
    if (status === 401 || status === 403) {
      clearInterval(polling.value);
      error.value = e;
      return;
    }
    if (silentDuringRestart && running.value) {
      pollFailures += 1;
      if (pollFailures <= MAX_POLL_FAILURES) {
        message.value = '核心容器正在重启，正在等待恢复连接…';
        return;
      }
      clearInterval(polling.value);
      message.value = '';
    }
    error.value = e;
  }
}

async function check() {
  busy.value = true;
  message.value = '';
  error.value = null;
  try {
    await send('/admin/updates/check', 'POST', {});
    await load();
    message.value = state.value?.available
      ? `发现新版本 ${state.value.latest}。`
      : '已是最新稳定版本。';
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}

async function apply() {
  const target = state.value?.latest;
  if (!target) return;
  if (
    !(await confirmAction(
      `将把站点更新到 ${target}。更新会先生成数据库备份、拉取新镜像并重启核心容器；健康检查失败会自动回滚。`,
    ))
  )
    return;
  busy.value = true;
  message.value = '';
  error.value = null;
  try {
    await send<UpdateRun>('/admin/updates/apply', 'POST', { tag: target });
    message.value = '更新已开始，请保持页面打开以查看进度。';
    watchRun();
    try {
      await load();
    } catch {
      // Core may already be restarting; keep polling via watchRun().
    }
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}

function watchRun() {
  clearInterval(polling.value);
  if (disposed) return;
  pollFailures = 0;
  polling.value = setInterval(async () => {
    if (disposed || pollingInFlight || document.hidden) return;
    pollingInFlight = true;
    try {
      await load(true);
      if (!running.value) clearInterval(polling.value);
    } finally {
      pollingInFlight = false;
    }
  }, 3000);
}

const runLabel: Record<string, string> = {
  idle: '空闲',
  checking: '正在检查',
  pulling: '正在拉取镜像',
  'backing-up': '正在备份数据库',
  restarting: '正在重启核心',
  succeeded: '更新成功',
  rolled_back: '已回滚',
  failed: '更新失败',
};

onMounted(async () => {
  await load();
  if (!disposed && running.value) watchRun();
});
onBeforeUnmount(() => {
  disposed = true;
  clearInterval(polling.value);
});
</script>

<template>
  <section class="updates-page">
    <header class="page-header">
      <h1>系统更新</h1>
      <div v-if="state" class="actions">
        <button :disabled="busy || !owner || !state.managed" @click="check">
          检查更新
        </button>
        <button
          class="primary"
          :disabled="
            busy || !owner || !state.managed || !state.available || running
          "
          @click="apply"
        >
          更新到 {{ state.latest || '最新版本' }}
        </button>
      </div>
    </header>
    <ErrorMessage :error="error" />
    <p v-if="!owner" class="notice warning">只有站点所有者可以检查或安装更新。</p>
    <p v-if="message" role="status" class="notice">{{ message }}</p>
    <p v-if="state && !state.managed" role="status" class="notice warning">
      在线更新服务未启动，博客仍可正常写作与发布。如需在线更新，请展开下方部署说明。
    </p>

    <section v-if="state" class="surface-panel">
      <dl class="facts">
        <div>
          <dt>当前版本</dt>
          <dd class="tabular">{{ state.current }}</dd>
        </div>
        <div>
          <dt>镜像仓库</dt>
          <dd><code>{{ state.repository }}</code></dd>
        </div>
        <div>
          <dt>最新稳定版本</dt>
          <dd class="tabular">{{ state.latest || '尚未检查' }}</dd>
        </div>
        <div>
          <dt>上次检查</dt>
          <dd class="tabular">
            {{ state.checkedAt ? dateText(state.checkedAt) : '—' }}
          </dd>
        </div>
      </dl>
    </section>

    <section v-if="run" class="surface-panel">
      <h2>最近一次更新</h2>
      <dl class="facts">
        <div>
          <dt>状态</dt>
          <dd>
            <span
              :class="[
                'status',
                run.state === 'succeeded'
                  ? 'status-published'
                  : run.state === 'failed'
                    ? 'status-danger'
                    : run.state === 'rolled_back'
                      ? 'status-warn'
                      : run.state !== 'idle'
                        ? 'status-info'
                        : '',
              ]"
              >{{ runLabel[run.state] || run.state }}</span
            >
          </dd>
        </div>
        <div>
          <dt>版本</dt>
          <dd class="tabular">{{ run.from || '—' }} → {{ run.to }}</dd>
        </div>
        <div>
          <dt>开始时间</dt>
          <dd class="tabular">{{ dateText(run.startedAt) }}</dd>
        </div>
        <div>
          <dt>结束时间</dt>
          <dd class="tabular">
            {{ run.finishedAt ? dateText(run.finishedAt) : '进行中' }}
          </dd>
        </div>
        <div v-if="run.backupPath" class="wide">
          <dt>更新前备份</dt>
          <dd>
            <code>{{ run.backupPath }}</code>
            <span v-if="run.state === 'failed'" class="hint">
              （如涉及数据库结构变更，请按该备份路径离线恢复）
            </span>
          </dd>
        </div>
      </dl>
      <p v-if="run.message" class="notice">{{ run.message }}</p>
    </section>

    <details class="settings-section">
      <summary>更新机制与部署说明</summary>
      <p class="muted">
        更新由独立边车 <code>sedge-updater</code> 执行，只安装 CNB 仓库中的
        <code>vX.Y.Z</code> 稳定版本；停止边车不影响写作、预览、构建与发布。
        需要启用时可在服务器执行 <code>docker compose up -d updater</code>。
      </p>
      <ol class="notes-list">
        <li>生成一份 SQLite 一致性备份，备份失败则不继续。</li>
        <li>拉取目标镜像并原子更新编排目录中的 <code>.env</code>。</li>
        <li>
          执行 <code>docker compose up -d core</code> 并轮询
          <code>/health</code>。
        </li>
        <li>健康检查超时则恢复旧 <code>.env</code> 与旧镜像并重新启动。</li>
      </ol>
    </details>
  </section>
</template>

<style scoped>
.updates-page {
  display: grid;
  gap: 16px;
}
.surface-panel {
  border: 1px solid var(--line);
  border-radius: var(--radius-md);
  background: var(--surface);
  padding: 18px 20px;
}
.facts {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
  gap: 14px 20px;
  margin: 0;
}
.facts .wide {
  grid-column: 1 / -1;
}
dt {
  font-size: var(--text-xs);
  color: var(--muted);
}
dd {
  margin: 4px 0 0;
  font-size: var(--text-sm);
  font-weight: 500;
  word-break: break-all;
}
.notice {
  margin: 0;
}
.hint {
  font-size: var(--text-xs);
  color: var(--muted);
}
.notes-list {
  margin: 8px 0 0;
  padding-left: 20px;
  font-size: var(--text-sm);
  color: var(--ink-secondary);
  line-height: 1.75;
}
</style>
