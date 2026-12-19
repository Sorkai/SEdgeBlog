<script setup lang="ts">
import {
  ref,
  computed,
  onMounted,
  onBeforeUnmount,
  watch,
  nextTick,
} from 'vue';
import katex from 'katex';
import {
  createVisualEditor,
  type VisualAdapter,
  type VisualSelection,
} from '../editor/milkdown';
import type { EditorAdapter, InsertionAnchor } from '../editor/adapter';
const props = defineProps<{
  modelValue: string;
  format: 'markdown' | 'html';
  disabled?: boolean;
}>();
const emit = defineEmits<{
  'update:modelValue': [value: string];
  upload: [files: File[], anchor: InsertionAnchor];
  composition: [active: boolean];
  source: [position?: number];
  ready: [];
  failed: [];
}>();
const host = ref<HTMLElement>(),
  toolbar = ref<HTMLElement>(),
  error = ref(''),
  loading = ref(true),
  slashOpen = ref(false),
  linkOpen = ref(false),
  linkUrl = ref(''),
  linkError = ref(''),
  formulaOpen = ref(false),
  formulaValue = ref(''),
  formulaBlock = ref(false),
  formulaPosition = ref<number | undefined>();
const selection = ref<VisualSelection>({
  block: 'paragraph',
  level: 0,
  codeLanguage: '',
  inTable: false,
  canMoveUp: false,
  canMoveDown: false,
});
let adapter: VisualAdapter | undefined,
  disposed = false;
const formulaPreview = computed(() =>
  katex.renderToString(formulaValue.value, {
    displayMode: formulaBlock.value,
    throwOnError: false,
    trust: false,
  }),
);
const blockValue = computed(() =>
  selection.value.block === 'heading'
    ? `h${selection.value.level}`
    : selection.value.block === 'code_block'
      ? 'code'
      : selection.value.block === 'blockquote'
        ? 'quote'
        : 'paragraph',
);
function command(name: string, value?: unknown) {
  if (slashOpen.value) {
    adapter?.clearSlash();
    slashOpen.value = false;
  }
  adapter?.command(name, value);
}
function block(event: Event) {
  const value = (event.target as HTMLSelectElement).value;
  if (value.startsWith('h')) command('heading', Number(value.slice(1)));
  else command(value);
}
function openLink() {
  linkOpen.value = true;
  linkUrl.value = '';
  linkError.value = '';
  nextTick(() =>
    toolbar.value?.querySelector<HTMLInputElement>('[data-link-url]')?.focus(),
  );
}
function applyLink() {
  let url: URL;
  try {
    url = new URL(linkUrl.value, location.origin);
  } catch {
    linkError.value = '请输入有效链接';
    return;
  }
  if (
    !['http:', 'https:', 'mailto:'].includes(url.protocol) ||
    url.username ||
    url.password
  ) {
    linkError.value = '请使用网页或邮件地址';
    return;
  }
  command('link', { href: linkUrl.value, title: null });
  linkOpen.value = false;
}
function openFormula(block: boolean, value = '', position?: number) {
  if (slashOpen.value) {
    adapter?.clearSlash();
    slashOpen.value = false;
  }
  formulaValue.value = value;
  formulaBlock.value = block;
  formulaPosition.value = position;
  formulaOpen.value = true;
  nextTick(() =>
    toolbar.value
      ?.querySelector<HTMLTextAreaElement>('[data-formula]')
      ?.focus(),
  );
}
function applyFormula() {
  if (!formulaValue.value.trim()) return;
  adapter?.formula(
    formulaValue.value,
    formulaBlock.value,
    formulaPosition.value,
  );
  formulaOpen.value = false;
}
const slashItems = [
  { label: '段落', name: 'paragraph' },
  { label: '二级标题', name: 'heading', value: 2 },
  { label: '无序列表', name: 'bullet' },
  { label: '有序列表', name: 'ordered' },
  { label: '任务列表', name: 'task' },
  { label: '引用', name: 'quote' },
  { label: '代码', name: 'code' },
  { label: '表格', name: 'table', value: { row: 3, col: 3 } },
];
function menuKey(event: KeyboardEvent) {
  const buttons = Array.from(
    (event.currentTarget as HTMLElement).querySelectorAll<HTMLButtonElement>(
      'button',
    ),
  );
  const current = buttons.indexOf(document.activeElement as HTMLButtonElement);
  if (event.key === 'Escape') {
    slashOpen.value = false;
    adapter?.focus();
    event.preventDefault();
  }
  if (['ArrowDown', 'ArrowUp'].includes(event.key)) {
    event.preventDefault();
    buttons[
      (current + (event.key === 'ArrowDown' ? 1 : buttons.length - 1)) %
        buttons.length
    ]?.focus();
  }
}
onMounted(async () => {
  if (!host.value) return;
  try {
    const result = await createVisualEditor(host.value, {
      body: props.modelValue,
      disabled: props.disabled,
      onChange: (value) => {
        error.value = '';
        emit('update:modelValue', value);
      },
      onError: (message) => {
        error.value = message;
      },
      onComposition: (active) => emit('composition', active),
      onUpload: (files, anchor) => emit('upload', files, anchor),
      onSource: (position) => emit('source', position),
      onSelection: (value) => (selection.value = value),
      onFormula: (value, block, position) =>
        openFormula(block, value, position),
      onSlash: () => {
        slashOpen.value = true;
        nextTick(() =>
          toolbar.value
            ?.querySelector<HTMLButtonElement>('[role=menu] button')
            ?.focus(),
        );
      },
    });
    if (disposed) {
      result.destroy();
      return;
    }
    adapter = result;
    // Mounting Milkdown is asynchronous. Recovery/template changes and access
    // changes received before it resolves must apply before the editor is ready.
    adapter.applyDocument({ body: props.modelValue, format: 'markdown' });
    if (adapter.applyFailed) {
      adapter.destroy();
      adapter = undefined;
      error.value = '可视化编辑无法载入这份正文，请使用源码继续。';
      emit('failed');
      return;
    }
    adapter.setDisabled(!!props.disabled);
    emit('ready');
  } catch (cause) {
    adapter?.destroy();
    adapter = undefined;
    error.value =
      cause instanceof Error
        ? cause.message
        : '可视化编辑未能加载，请使用源码继续';
    emit('failed');
  } finally {
    loading.value = false;
  }
});
watch(
  () => props.modelValue,
  (value) => {
    if (!adapter || adapter.getDocument().body === value) return;
    adapter.applyDocument({ body: value, format: 'markdown' });
    // applyDocument reports a rejected body instead of throwing. The visual
    // editor then holds a different body than the parent, so continuing here
    // would let the next autosave write the stale body back. Hand the user
    // back to the source editor, which can represent any body verbatim.
    if (adapter.applyFailed) {
      error.value = '可视化编辑无法载入这份正文，已切回源码编辑以免丢失修改。';
      emit('failed');
    }
  },
);
watch(
  () => props.disabled,
  (value) => adapter?.setDisabled(!!value),
);
onBeforeUnmount(() => {
  disposed = true;
  adapter?.destroy();
});
const exposed: EditorAdapter = {
  getDocument: () =>
    adapter?.getDocument() || { body: props.modelValue, format: props.format },
  applyDocument: (doc) => adapter?.applyDocument(doc),
  focus: (position) => adapter?.focus(position),
  captureInsertion: (position) =>
    adapter?.capture(position) || {
      from: 0,
      to: 0,
      valid: false,
      mode: 'visual',
    },
  capture: (position) =>
    adapter?.capture(position) || {
      from: 0,
      to: 0,
      valid: false,
      mode: 'visual',
    },
  track: (anchor) => adapter?.track(anchor) || anchor,
  insertUploadedAsset: (anchor, text) =>
    adapter?.insertAt(anchor, text) || false,
  insertAt: (anchor, text) => adapter?.insertAt(anchor, text) || false,
  cancelInsertion: (anchor) => adapter?.release(anchor),
  release: (anchor) => adapter?.release(anchor),
  onChange: (listener) => adapter?.onChange(listener) || (() => {}),
  destroy: () => adapter?.destroy(),
  insert: (text) => adapter?.insert(text),
  exportInsertion: (anchor) => adapter?.exportInsertion(anchor),
  importInsertion: (anchor) => adapter?.importInsertion(anchor),
};
defineExpose(exposed);
</script>
<template>
  <div class="visual-editor">
    <div ref="toolbar" class="visual-toolbar">
      <fieldset :disabled="disabled || loading">
        <legend class="sr-only">正文格式工具</legend>
        <div class="format-tools" role="toolbar" aria-label="正文格式">
          <label class="sr-only" for="visual-block-type">段落样式</label>
          <select id="visual-block-type" :value="blockValue" @change="block">
            <option value="paragraph">段落</option>
            <option v-for="level in 6" :key="level" :value="`h${level}`">
              标题 {{ level }}
            </option>
            <option value="quote">引用</option>
            <option value="code">代码</option>
          </select>
          <span class="tool-sep" aria-hidden="true" />
          <button
            type="button"
            class="tool-btn"
            title="粗体"
            aria-label="粗体"
            @mousedown.prevent
            @click="command('bold')"
          >
            <strong>B</strong>
          </button>
          <button
            type="button"
            class="tool-btn"
            title="斜体"
            aria-label="斜体"
            @mousedown.prevent
            @click="command('italic')"
          >
            <em class="tool-serif">I</em>
          </button>
          <button
            type="button"
            class="tool-btn"
            title="删除线"
            aria-label="删除线"
            @mousedown.prevent
            @click="command('strike')"
          >
            <s>S</s>
          </button>
          <button
            type="button"
            class="tool-btn"
            title="行内代码"
            aria-label="行内代码"
            @mousedown.prevent
            @click="command('inlineCode')"
          >
            <svg viewBox="0 0 24 24" aria-hidden="true">
              <path d="m16 18 6-6-6-6M8 6l-6 6 6 6" />
            </svg>
          </button>
          <button
            type="button"
            class="tool-btn"
            title="链接"
            aria-label="链接"
            @mousedown.prevent
            @click="openLink"
          >
            <svg viewBox="0 0 24 24" aria-hidden="true">
              <path
                d="M10 13a5 5 0 0 0 7.5.5l2.5-2.5a5 5 0 0 0-7-7L11.5 5.5M14 11a5 5 0 0 0-7.5-.5L4 13a5 5 0 0 0 7 7l1.5-1.5"
              />
            </svg>
          </button>
          <span class="tool-sep" aria-hidden="true" />
          <button
            type="button"
            class="tool-btn"
            title="无序列表"
            aria-label="无序列表"
            @mousedown.prevent
            @click="command('bullet')"
          >
            <svg viewBox="0 0 24 24" aria-hidden="true">
              <path d="M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01" />
            </svg>
          </button>
          <button
            type="button"
            class="tool-btn"
            title="有序列表"
            aria-label="有序列表"
            @mousedown.prevent
            @click="command('ordered')"
          >
            <svg viewBox="0 0 24 24" aria-hidden="true">
              <path d="M10 6h11M10 12h11M10 18h11M4 6h1v4M4 10h2M4 16h2" />
            </svg>
          </button>
          <button
            type="button"
            class="tool-btn"
            title="任务列表"
            aria-label="任务列表"
            @mousedown.prevent
            @click="command('task')"
          >
            <svg viewBox="0 0 24 24" aria-hidden="true">
              <path d="M5 4h14a1 1 0 0 1 1 1v14a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1Zm3 8 3 3 5-5" />
            </svg>
          </button>
          <span class="tool-sep" aria-hidden="true" />
          <button
            type="button"
            class="tool-btn"
            title="表格"
            aria-label="表格"
            @mousedown.prevent
            @click="command('table', { row: 3, col: 3 })"
          >
            <svg viewBox="0 0 24 24" aria-hidden="true">
              <path d="M4 4h16a1 1 0 0 1 1 1v14a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1ZM3 9h18M9 20V9" />
            </svg>
          </button>
          <button
            type="button"
            class="tool-btn"
            title="行内公式"
            aria-label="行内公式"
            @mousedown.prevent
            @click="openFormula(false)"
          >
            <span class="tool-serif">∑</span>
          </button>
          <button
            type="button"
            class="tool-btn tool-btn-wide"
            title="块公式"
            aria-label="块公式"
            @mousedown.prevent
            @click="openFormula(true)"
          >
            <span class="tool-serif">∑块</span>
          </button>
          <span class="tool-sep" aria-hidden="true" />
          <button
            type="button"
            class="tool-btn"
            :disabled="!selection.canMoveUp"
            title="上移段落 (Alt + Shift + ↑)"
            aria-label="上移段落"
            @mousedown.prevent
            @click="adapter?.moveBlock(-1)"
          >
            <svg viewBox="0 0 24 24" aria-hidden="true">
              <path d="M12 19V5M6 11l6-6 6 6" />
            </svg>
          </button>
          <button
            type="button"
            class="tool-btn"
            :disabled="!selection.canMoveDown"
            title="下移段落 (Alt + Shift + ↓)"
            aria-label="下移段落"
            @mousedown.prevent
            @click="adapter?.moveBlock(1)"
          >
            <svg viewBox="0 0 24 24" aria-hidden="true">
              <path d="M12 5v14M6 13l6 6 6-6" />
            </svg>
          </button>
          <span class="tool-spacer" />
          <button
            type="button"
            class="tool-btn"
            title="撤销"
            aria-label="撤销"
            @mousedown.prevent
            @click="command('undo')"
          >
            <svg viewBox="0 0 24 24" aria-hidden="true">
              <path d="M3 7v6h6M21 17a9 9 0 0 0-9-9 9 9 0 0 0-6 2.3L3 13" />
            </svg>
          </button>
          <button
            type="button"
            class="tool-btn"
            title="重做"
            aria-label="重做"
            @mousedown.prevent
            @click="command('redo')"
          >
            <svg viewBox="0 0 24 24" aria-hidden="true">
              <path d="M21 7v6h-6M3 17a9 9 0 0 1 9-9 9 9 0 0 1 6 2.3l3 2.7" />
            </svg>
          </button>
        </div>
        <div v-if="selection.block === 'code_block'" class="block-tools">
          <label
            >代码语言<input
              :value="selection.codeLanguage"
              aria-label="代码语言"
              placeholder="例如 javascript"
              @change="
                command(
                  'codeLanguage',
                  ($event.target as HTMLInputElement).value,
                )
              "
          /></label>
        </div>
        <div
          v-if="selection.inTable"
          class="table-tools"
          role="toolbar"
          aria-label="表格操作"
        >
          <button type="button" @mousedown.prevent @click="command('addRow')">
            添加行</button
          ><button
            type="button"
            @mousedown.prevent
            @click="command('addColumn')"
          >
            添加列</button
          ><button
            type="button"
            @mousedown.prevent
            @click="command('deleteCells')"
          >
            删除所选行列</button
          ><button
            type="button"
            @mousedown.prevent
            @click="command('align', 'left')"
          >
            左对齐</button
          ><button
            type="button"
            @mousedown.prevent
            @click="command('align', 'center')"
          >
            居中</button
          ><button
            type="button"
            @mousedown.prevent
            @click="command('align', 'right')"
          >
            右对齐
          </button>
        </div>
        <div
          v-if="slashOpen"
          class="slash-menu"
          role="menu"
          aria-label="插入内容"
          @keydown="menuKey"
        >
          <button
            v-for="item in slashItems"
            :key="item.name"
            type="button"
            role="menuitem"
            @click="command(item.name, item.value)"
          >
            {{ item.label }}</button
          ><button type="button" role="menuitem" @click="openFormula(true)">
            公式</button
          ><button
            type="button"
            role="menuitem"
            @click="
              slashOpen = false;
              adapter?.focus();
            "
          >
            关闭菜单
          </button>
        </div>
        <div v-if="linkOpen" class="inline-tool">
          <label
            >链接地址<input
              v-model="linkUrl"
              data-link-url
              placeholder="https://…"
              @keydown.enter.prevent="applyLink" /></label
          ><button type="button" @click="applyLink">应用链接</button
          ><button
            type="button"
            @click="
              linkOpen = false;
              adapter?.focus();
            "
          >
            取消
          </button>
          <p v-if="linkError" role="alert">{{ linkError }}</p>
        </div>
        <div v-if="formulaOpen" class="formula-tool">
          <label
            >{{ formulaBlock ? '块公式' : '行内公式'
            }}<textarea
              v-model="formulaValue"
              data-formula
              rows="3"
              placeholder="例如 \frac{a}{b}"
            />
          </label>
          <div class="formula-preview" v-html="formulaPreview" />
          <div class="actions">
            <button type="button" @click="applyFormula">应用公式</button
            ><button
              type="button"
              @click="
                formulaOpen = false;
                adapter?.focus();
              "
            >
              取消
            </button>
          </div>
        </div>
      </fieldset>
    </div>
    <p v-if="loading" role="status">正在打开编辑器…</p>
    <div v-if="error" class="notice" role="alert">
      {{ error }}
      <button type="button" @click="emit('source')">打开源码</button>
    </div>
    <div ref="host" class="visual-document" />
  </div>
</template>
<style scoped>
.visual-editor {
  min-width: 0;
}
.visual-toolbar {
  padding: 5px 8px;
  border: 1px solid var(--line);
  border-radius: var(--radius-md);
  background: var(--canvas);
  margin-bottom: 16px;
}
fieldset {
  padding: 0;
  margin: 0;
  border: 0;
  min-width: 0;
}
.format-tools,
.block-tools,
.table-tools {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 2px;
}
.format-tools select {
  width: auto;
  min-height: 28px;
  height: 28px;
  padding: 0 8px;
  font-size: 12px;
  font-weight: 500;
  border: 0;
  background: transparent;
  color: var(--ink-secondary);
}
.format-tools select:hover {
  background: var(--surface-subtle);
}
.tool-sep {
  width: 1px;
  height: 16px;
  background: var(--line-strong);
  margin: 0 4px;
  flex: none;
}
.tool-spacer {
  flex: 1;
}
.tool-btn {
  min-height: 28px;
  height: 28px;
  width: 28px;
  padding: 0;
  border: 0;
  border-radius: 5px;
  background: transparent;
  box-shadow: none;
  color: var(--ink-secondary);
  font-size: 13px;
}
.tool-btn-wide {
  width: auto;
  padding: 0 6px;
  font-size: 12px;
}
.tool-btn:hover:not(:disabled) {
  background: var(--surface-subtle);
  color: var(--ink);
}
.tool-btn svg {
  width: 15px;
  height: 15px;
  fill: none;
  stroke: currentColor;
  stroke-width: 1.75;
  stroke-linecap: round;
  stroke-linejoin: round;
}
.tool-serif {
  font-family: var(--font-serif);
  font-weight: 600;
}
.sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  overflow: hidden;
  clip: rect(0 0 0 0);
}
.block-tools button,
.table-tools button {
  min-height: 28px;
  padding: 0 8px;
  font-size: 12px;
}
.block-tools {
  margin-top: 6px;
  padding-top: 6px;
  border-top: 1px solid var(--line);
}
.block-tools label {
  display: flex;
  flex-direction: row;
  align-items: center;
  gap: 8px;
  font-size: 12px;
}
.block-tools input {
  width: 150px;
  min-height: 28px;
  font-size: 12px;
}
.table-tools {
  margin-top: 6px;
  padding-top: 6px;
  border-top: 1px solid var(--line);
  gap: 4px;
}
.inline-tool {
  display: flex;
  align-items: end;
  gap: 0.5rem;
  flex-wrap: wrap;
  padding: 0.75rem 0;
}
.inline-tool label {
  flex: 1;
  display: grid;
  gap: 0.3rem;
}
.formula-tool {
  display: grid;
  gap: 0.6rem;
  padding: 0.8rem 0;
}
.formula-tool label {
  display: grid;
  gap: 0.3rem;
}
.formula-preview {
  overflow: auto;
}
.slash-menu {
  display: flex;
  flex-wrap: wrap;
  gap: 0.4rem;
  padding: 0.75rem 0;
}
.visual-document {
  min-height: 520px;
  overflow: auto;
}
.visual-document :deep(.ProseMirror) {
  padding: 0.5rem 0.25rem 2rem 1.8rem;
  outline: none;
  min-height: 460px;
  font-size: 16px;
  line-height: 1.85;
  overflow-wrap: anywhere;
  white-space: pre-wrap;
}
.visual-document :deep(.ProseMirror:focus-visible) {
  outline: none;
}
.visual-document :deep(p) {
  margin: 0.6rem 0;
}
.visual-document :deep(h1),
.visual-document :deep(h2),
.visual-document :deep(h3) {
  line-height: 1.4;
  margin: 1.25rem 0 0.7rem;
}
.visual-document :deep(blockquote) {
  border-left: 2px solid var(--line-strong);
  margin: 1rem 0;
  padding-left: 1rem;
  color: var(--muted);
}
.visual-document :deep(pre) {
  white-space: pre;
  overflow: auto;
  background: var(--surface-subtle);
  padding: 0.9rem;
  border-radius: var(--radius-sm);
  line-height: 1.6;
  font-family: var(--font-mono);
}
.visual-document :deep(code) {
  font-family: var(--font-mono);
  background: var(--surface-subtle);
  border-radius: 4px;
  padding: 0.1em 0.35em;
}
.visual-document :deep(img) {
  max-width: 100%;
  height: auto;
}
.visual-document :deep(table) {
  border-collapse: collapse;
  width: 100%;
  table-layout: fixed;
}
.visual-document :deep(td),
.visual-document :deep(th) {
  border: 1px solid var(--line);
  padding: 0.4rem;
  min-width: 70px;
  vertical-align: top;
}
.visual-document :deep(.selectedCell) {
  background: var(--accent-soft);
}
.visual-document :deep(.visual-source-block) {
  border-block: 1px solid var(--line);
  padding: 0.8rem 0;
  margin: 1rem 0;
  white-space: normal;
}
.visual-document :deep(.visual-source-block pre) {
  font-size: 0.82rem;
  max-height: 220px;
  margin: 0.4rem 0;
}
.visual-document :deep(.visual-source-block strong) {
  font-size: 0.82rem;
  color: var(--muted);
}
.visual-document :deep(.visual-media-preview video),
.visual-document :deep(.visual-media-preview audio) {
  display: block;
  max-width: 100%;
  max-height: 420px;
  margin-block: 12px;
}
.visual-document :deep(.visual-math-inline),
.visual-document :deep(.visual-math-block) {
  cursor: pointer;
}
.visual-document :deep(.visual-math-block) {
  overflow: auto;
  padding: 1rem 0;
}
.visual-document :deep(.visual-block-handle) {
  position: absolute;
  margin-left: -2rem;
  margin-top: 0.55rem;
  width: 24px;
  min-height: 32px;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--muted);
  cursor: grab;
}
.visual-document :deep(.ProseMirror-selectednode) {
  outline: 2px solid var(--accent);
  outline-offset: 2px;
}
.visual-document :deep(li[data-item-type='task']) {
  display: flex;
  gap: 0.5rem;
  list-style: none;
}
.visual-document :deep(li[data-item-type='task'] > input) {
  flex: none;
  margin-top: 0.8rem;
  width: 18px;
  height: 18px;
}
.visual-document :deep(li[data-item-type='task'] > div) {
  flex: 1;
  min-width: 0;
}
.visual-document :deep(li[data-item-type='task'][data-checked='true'] > div) {
  text-decoration: line-through;
  color: var(--muted);
}
@media (max-width: 700px) {
  .tool-btn,
  .format-tools select,
  .block-tools button,
  .table-tools button {
    min-height: 44px;
    min-width: 40px;
  }
  .visual-document :deep(.ProseMirror) {
    padding: 0.75rem 0.5rem 2rem 1.7rem;
  }
  .visual-toolbar {
    padding: 6px;
  }
  .visual-document :deep(.visual-block-handle) {
    margin-left: -1.7rem;
  }
}
</style>
