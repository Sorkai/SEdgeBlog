<script setup lang="ts">
import { confirmAction } from '../confirmation';
import { ref, computed, onMounted, onBeforeUnmount, watch } from 'vue';
import { useRouter } from 'vue-router';
import type { AdminContent, ContentInput, PluginState } from '@sedge/contracts';
import { api, send, dateText, ApiFailure, session } from '../api';
import { WritingBatchSchema } from '../../../../packages/contracts/src/writing';
import ErrorMessage from '../components/ErrorMessage.vue';
import { publicationPermissions } from '../publication-permissions';

import PublishReason from '../components/PublishReason.vue';
import Icon from '../components/Icon.vue';
import { contentMeta } from '../content-meta';
const permissions = computed(() => publicationPermissions(session.value?.role));
const publishReason = ref('');

const props = defineProps<{ kind: ContentInput['kind'] }>();
const router = useRouter(),
  items = ref<AdminContent[]>([]),
  query = ref(''),
  appliedQuery = ref(''),
  filter = ref('all'),
  page = ref(1),
  pageSize = 20,
  total = ref(0),
  selected = ref<string[]>([]);
const loading = ref(false),
  busy = ref(false),
  error = ref<unknown>(null);
const totalPages = computed(() =>
  Math.max(1, Math.ceil(total.value / pageSize)),
);
const meta = computed(() => contentMeta[props.kind]);
const section = computed(() => meta.value.section);
const title = computed(() => meta.value.title);
const destinationGroup = ref(''),
  message = ref(''),
  group = ref(''),
  groupOptions = ref<string[]>([]),
  plugins = ref<PluginState[]>([]);
const disabled = computed(
  () =>
    !!meta.value.plugin &&
    !plugins.value.find((x) => x.id === meta.value.plugin)?.enabled,
);
const groups = computed(() => groupOptions.value);
function status(item: AdminContent) {
  return item.withdrawn
    ? '已撤回'
    : item.publishedRevision === null
      ? '草稿'
      : item.publishedRevision !== item.revision
        ? '有改动'
        : '已发布';
}
function statusClass(item: AdminContent) {
  return item.withdrawn
    ? 'status-withdrawn'
    : item.publishedRevision === null
      ? ''
      : item.publishedRevision !== item.revision
        ? 'status-changed'
        : 'status-published';
}
const statusFilters = [
  { value: 'all', label: '全部' },
  { value: 'draft', label: '草稿' },
  { value: 'changed', label: '有改动' },
  { value: 'published', label: '已发布' },
  { value: 'withdrawn', label: '已撤回' },
];
const selectable = computed(() =>
  items.value.filter((x) => !x.withdrawn).slice(0, 100),
);
const selectedHere = computed(() =>
  selectable.value.filter((x) => selected.value.includes(x.id)),
);
const allSelected = computed(
  () =>
    !!selectable.value.length &&
    selectedHere.value.length === selectable.value.length,
);
function selectAll() {
  selected.value = allSelected.value
    ? selected.value.filter((id) => !selectable.value.some((x) => x.id === id))
    : [...new Set([...selected.value, ...selectable.value.map((x) => x.id)])];
}
let loadId = 0;
const currentOwner = () =>
  session.value?.accountId || session.value?.username || '';
const batchKey = (owner: string) =>
  `sedge-writing-batch:${encodeURIComponent(owner)}`;
function listQuery() {
  const params = new URLSearchParams({
    kind: props.kind,
    status: filter.value,
    page: String(page.value),
    pageSize: String(pageSize),
  });
  if (appliedQuery.value) params.set('q', appliedQuery.value);
  if (group.value) params.set('group', group.value);
  return `/admin/contents?${params}`;
}
async function load() {
  const version = ++loadId;
  loading.value = true;
  error.value = null;
  try {
    const [result, list] = await Promise.all([
      api<{
        items: AdminContent[];
        total: number;
        page: number;
        pageSize: number;
        totalPages: number;
      }>(listQuery()),
      api<PluginState[]>('/admin/writing/plugins'),
    ]);
    if (version !== loadId) return;
    try {
      const pending = JSON.parse(
        localStorage.getItem(batchKey(currentOwner())) || 'null',
      );
      batchPending.value = WritingBatchSchema.safeParse(pending).success
        ? pending
        : null;
    } catch {
      batchPending.value = null;
    }
    items.value = result.items;
    total.value = result.total;
    plugins.value = list;
    selected.value = selected.value.filter((id) =>
      result.items.some((x) => x.id === id),
    );
  } catch (e) {
    if (version !== loadId) return;
    error.value = e;
  } finally {
    if (version === loadId) loading.value = false;
  }
  if (props.kind !== 'link') {
    groupOptions.value = [];
    return;
  }
  // 分组名称来自未筛选的列表，这样选择框不会只列出当前页的分组。
  try {
    const all = await api<AdminContent[]>(
      `/admin/contents?kind=${encodeURIComponent(props.kind)}`,
    );
    if (version !== loadId) return;
    groupOptions.value = [
      ...new Set(
        all
          .map((x) => x.content.features?.link?.group)
          .filter((name): name is string => !!name),
      ),
    ];
  } catch {}
}
const batchField = ref('tags'),
  batchText = ref(''),
  batchToggle = ref(true);
const batchPending = ref<Record<string, unknown> | null>(null);
function selections() {
  return items.value
    .filter((x) => selected.value.includes(x.id))
    .map((x) => ({ id: x.id, revision: x.revision }));
}
async function submitBatch(request: Record<string, unknown>) {
  const owner = currentOwner();
  if (
    !owner ||
    busy.value ||
    (request.action === 'publish' && !permissions.value.publish)
  )
    return;
  busy.value = true;
  error.value = null;
  message.value = '';
  batchPending.value = request;
  try {
    localStorage.setItem(batchKey(owner), JSON.stringify(request));
    const result = await send<{ contents?: AdminContent[]; release?: unknown }>(
      '/admin/writing/batch',
      'POST',
      request,
    );
    localStorage.removeItem(batchKey(owner));
    if (owner !== currentOwner()) return;
    batchPending.value = null;
    if (request.action === 'publish') publishReason.value = '';
    if (result.contents) {
      const changed = new Map(result.contents.map((x) => [x.id, x]));
      items.value = items.value.map((x) => changed.get(x.id) || x);
      selected.value = [];
      message.value = `已保存 ${result.contents.length} 项草稿，发布后生效。`;
    } else await router.push('/releases');
  } catch (e) {
    if (owner !== currentOwner()) return;
    error.value = e;
    if (e instanceof ApiFailure && [400, 409, 422].includes(e.status)) {
      batchPending.value = null;
      try {
        localStorage.removeItem(batchKey(owner));
      } catch {}
    }
  } finally {
    busy.value = false;
  }
}
async function updateBatch(patch: Record<string, unknown>) {
  if (
    busy.value ||
    disabled.value ||
    !selected.value.length ||
    batchPending.value
  )
    return;
  if (
    !(await confirmAction(
      `修改选中的 ${selected.value.length} 项内容？全部保存为新草稿，发布后生效。`,
    ))
  )
    return;
  await submitBatch({
    operationId: crypto.randomUUID(),
    action: 'update',
    selections: selections(),
    patch,
  });
}
async function moveGroup() {
  await updateBatch({ group: destinationGroup.value.trim() });
}
async function editSelected() {
  const field = batchField.value;
  await updateBatch({
    [field]: ['tags', 'categories'].includes(field)
      ? batchText.value
          .split(/[,，]/)
          .map((x) => x.trim())
          .filter(Boolean)
      : batchToggle.value,
  });
}
async function publish() {
  if (!permissions.value.publish) return;
  if (
    busy.value ||
    disabled.value ||
    !selected.value.length ||
    batchPending.value
  )
    return;
  if (
    !(await confirmAction(
      `发布选中的 ${selected.value.length} 项${title.value}？仅使用列表中的已保存版本。`,
    ))
  )
    return;
  await submitBatch({
    operationId: crypto.randomUUID(),
    action: 'publish',
    selections: selections(),
    ...(permissions.value.override
      ? { reason: publishReason.value.trim() }
      : {}),
  });
}

let searchTimer: ReturnType<typeof setTimeout> | undefined;
watch(
  () => props.kind,
  () => {
    query.value = '';
    appliedQuery.value = '';
    group.value = '';
    filter.value = 'all';
    page.value = 1;
    selected.value = [];
    void load();
  },
);
// 搜索词去抖后交给服务端筛选，避免把整份内容拉回浏览器再过滤。
watch(query, (value) => {
  clearTimeout(searchTimer);
  searchTimer = setTimeout(() => {
    appliedQuery.value = value.trim();
    page.value = 1;
    selected.value = [];
    void load();
  }, 250);
});
onBeforeUnmount(() => {
  clearTimeout(searchTimer);
  loadId++;
});
watch([filter, group], () => {
  page.value = 1;
  selected.value = [];
  void load();
});
watch(currentOwner, () => {
  batchPending.value = null;
  items.value = [];
  selected.value = [];
  if (currentOwner()) void load();
});
onMounted(load);
</script>
<template>
  <header class="page-header">
    <div class="page-title-group">
      <h1>{{ title }}</h1>
      <span v-if="!loading && total" class="page-count">{{ total }} 项</span>
    </div>
    <RouterLink class="button primary" :to="`/${section}/new`"
      ><Icon name="plus" :size="15" />{{ meta.create }}</RouterLink
    >
  </header>
  <ErrorMessage :error="error" />
  <div v-if="batchPending" class="notice warning">
    <p>这批操作的结果尚未核对。重试会使用同一操作，不会重复创建修订或发布。</p>
    <div class="actions">
      <button
        :disabled="
          busy || (batchPending.action === 'publish' && !permissions.publish)
        "
        @click="submitBatch(batchPending!)"
      >
        核对并重试
      </button>
    </div>
  </div>
  <p v-if="message" class="notice success" role="status">{{ message }}</p>
  <p v-if="disabled" class="notice warning">
    {{ title }}功能尚未启用，现有内容保留。
    <template v-if="permissions.manageSite"
      ><RouterLink :to="`/plugins?plugin=${meta.plugin}`">启用功能</RouterLink
      >后可继续编辑。</template
    >
    <template v-else>请联系站点所有者或管理员启用后继续编辑。</template>
  </p>
  <div class="toolbar">
    <div class="segmented" role="group" aria-label="状态筛选">
      <button
        v-for="item in statusFilters"
        :key="item.value"
        type="button"
        :aria-pressed="filter === item.value"
        :disabled="busy"
        @click="filter = item.value"
      >
        {{ item.label }}
      </button>
    </div>
    <div class="toolbar-end">
      <label v-if="kind === 'link'" class="sr-only" for="link-group-filter"
        >分组</label
      >
      <select
        v-if="kind === 'link'"
        id="link-group-filter"
        v-model="group"
        aria-label="分组"
        :disabled="busy"
      >
        <option value="">全部分组</option>
        <option v-for="name in groups" :key="name" :value="name">
          {{ name }}
        </option>
      </select>
      <div class="search">
        <div class="search-input-wrap">
          <Icon name="search" :size="14" />
          <input
            v-model="query"
            :disabled="busy"
            type="search"
            aria-label="搜索"
            placeholder="搜索标题、路径或标签…"
          />
        </div>
      </div>
      <button
        class="icon-btn"
        type="button"
        title="刷新"
        aria-label="刷新"
        :disabled="loading || busy"
        @click="load"
      >
        <Icon name="refresh" :size="15" />
      </button>
    </div>
  </div>
  <div v-if="selected.length" class="selection-bar">
    <span class="count-pill">{{ selected.length }}</span>
    <span>项已选（每批最多 100 项）</span>
    <div class="actions grow" style="justify-content: flex-end">
      <template v-if="kind === 'link'">
        <input
          v-model="destinationGroup"
          style="width: 140px; min-height: 28px; font-size: 12px"
          maxlength="80"
          list="friend-group-list"
          placeholder="目标分组"
          aria-label="移至分组"
          :disabled="busy"
        />
        <datalist id="friend-group-list">
          <option v-for="name in groups" :key="name" :value="name" />
        </datalist>
        <button
          :disabled="busy || disabled || !destinationGroup.trim()"
          @click="moveGroup"
        >
          保存分组
        </button>
      </template>
      <button
        v-if="permissions.publish"
        class="primary"
        :disabled="busy || disabled || !!batchPending"
        @click="publish"
      >
        {{ busy ? '正在提交…' : '发布所选' }}
      </button>
      <button class="ghost" :disabled="busy" @click="selected = []">
        取消选择
      </button>
    </div>
  </div>
  <PublishReason
    v-if="selected.length && permissions.override"
    v-model="publishReason"
    :disabled="busy || !!batchPending"
    :required="
      error instanceof ApiFailure && error.code === 'OVERRIDE_REASON_REQUIRED'
    "
  />
  <p v-if="selected.length && session?.role === 'editor'" class="muted">
    所选修订须先通过审核。<RouterLink to="/reviews">查看投稿审核</RouterLink>
  </p>
  <div v-if="selected.length" class="toolbar">
    <label
      >批量修改<select v-model="batchField" :disabled="busy || !!batchPending">
        <option value="tags">替换标签</option>
        <option value="categories">替换分类</option>
        <option value="commentEnabled">留言开关</option>
        <option value="pinned">置顶</option>
      </select></label
    ><label v-if="['tags', 'categories'].includes(batchField)"
      >新值<input
        v-model="batchText"
        placeholder="以逗号分隔；留空清除"
        :disabled="busy || !!batchPending" /></label
    ><label v-else class="checkbox-label"
      ><input
        v-model="batchToggle"
        type="checkbox"
        :disabled="busy || !!batchPending"
      />开启</label
    ><button
      @click="editSelected"
      :disabled="busy || disabled || !!batchPending"
    >
      保存所选草稿
    </button>
  </div>
  <p v-if="loading" role="status" class="empty">正在读取{{ title }}…</p>
  <div v-else-if="!items.length && !error" class="empty">
    <h2>
      {{
        query || group || filter !== 'all'
          ? '没有符合条件的内容'
          : `还没有${title}`
      }}
    </h2>
    <p>
      {{
        query || group || filter !== 'all'
          ? '试试其他关键词，或切换状态筛选。'
          : kind === 'link'
            ? '添加朋友的网站地址，并按分组整理。'
            : kind === 'album'
              ? '创建相册，添加图片并安排阅读顺序。'
              : '从一段想法开始，写下值得分享的内容。'
      }}
    </p>
    <RouterLink
      v-if="!query && !group && filter === 'all'"
      class="button"
      :to="`/${section}/new`"
      >{{ meta.create }}</RouterLink
    >
  </div>
  <div v-else class="table-wrap">
    <table>
      <thead>
        <tr>
          <th class="check-cell">
            <input
              type="checkbox"
              :checked="allSelected"
              :disabled="busy || disabled"
              aria-label="选择全部筛选结果"
              @change="selectAll"
            />
          </th>
          <th>标题</th>
          <th class="status-col">状态</th>
          <th class="date-col">最后修改</th>
          <th class="row-actions-cell"></th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="item in items" :key="item.id">
          <td class="check-cell">
            <input
              type="checkbox"
              v-model="selected"
              :value="item.id"
              :disabled="
                busy ||
                item.withdrawn ||
                disabled ||
                (selected.length >= 100 && !selected.includes(item.id))
              "
              :aria-label="`选择 ${item.content.title}`"
            />
          </td>
          <td>
            <RouterLink class="content-title" :to="`/${section}/${item.id}`">{{
              item.content.title
            }}</RouterLink
            ><small v-if="kind === 'link'"
              >{{ item.content.features?.link?.group || '朋友' }} ·
              {{ item.content.features?.link?.url }}</small
            ><small v-else-if="kind === 'album'"
              >{{ item.content.features?.photos?.length || 0 }} 张图片</small
            ><small v-else>{{ item.content.path }}</small>
          </td>
          <td>
            <span :class="['status', statusClass(item)]">{{
              status(item)
            }}</span>
          </td>
          <td class="date-cell">{{ dateText(item.updatedAt) }}</td>
          <td class="row-actions-cell">
            <div class="row-actions">
              <RouterLink
                class="button icon-btn"
                :to="`/${section}/${item.id}`"
                title="编辑"
                :aria-label="`编辑 ${item.content.title}`"
                ><Icon name="post" :size="14"
              /></RouterLink>
            </div>
          </td>
        </tr>
      </tbody>
    </table>
    <nav v-if="totalPages > 1" class="pagination-bar" aria-label="分页">
      <span aria-live="polite"
        >第 {{ page }} / {{ totalPages }} 页，共 {{ total }} 项</span
      >
      <div class="actions">
        <button
          :disabled="busy || loading || page <= 1"
          @click="((page -= 1), load())"
        >
          上一页
        </button>
        <button
          :disabled="busy || loading || page >= totalPages"
          @click="((page += 1), load())"
        >
          下一页
        </button>
      </div>
    </nav>
  </div>
</template>
