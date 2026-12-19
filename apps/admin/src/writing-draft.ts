import type { ContentInput } from '@sedge/contracts';
export interface PendingWriting {
  operationId: string;
  contentId?: string;
  content: ContentInput;
}
export interface UploadRecovery {
  storagePolicyId?: string;
  operationId: string;
  name: string;
  anchor: { from: number; to: number };
  format: 'markdown' | 'html';
}
export interface RecoveryDraft {
  owner: string;
  kind: string;
  // producerId is the live document that wrote this copy. A page may only
  // remove a copy it produced itself.
  producerId?: string;
  content: ContentInput;
  baseline: string;
  updatedAt: string;
  pending: PendingWriting | null;
  uploads?: UploadRecovery[];
}
export const recoveryKey = (owner: string, id: string) =>
  `sedge-writing-v1:${encodeURIComponent(owner)}:${encodeURIComponent(id)}`;
export function readRecovery(
  storage: Pick<Storage, 'getItem'>,
  owner: string,
  id: string,
): RecoveryDraft | null {
  const value = storage.getItem(recoveryKey(owner, id));
  if (!value) return null;
  try {
    const draft = JSON.parse(value);
    if (
      draft.owner !== owner ||
      !draft.content ||
      typeof draft.content.body !== 'string' ||
      typeof draft.content.title !== 'string' ||
      typeof draft.baseline !== 'string' ||
      draft.content.body.length > 2000000
    )
      return null;
    return draft;
  } catch {
    return null;
  }
}
export interface RecoveryCandidate {
  key: string;
  draft: RecoveryDraft;
  ownDocument: boolean;
}
export function discoverRecoveries(
  storage: Pick<Storage, 'getItem' | 'length' | 'key'>,
  owner: string,
  contentId: string,
  documentId: string,
): RecoveryCandidate[] {
  const prefix = recoveryKey(owner, `${contentId}:`),
    ownKey = recoveryKey(owner, `${contentId}:${documentId}`),
    found: RecoveryCandidate[] = [];
  for (let index = 0; index < storage.length; index++) {
    const key = storage.key(index);
    if (!key?.startsWith(prefix)) continue;
    try {
      const storedId = decodeURIComponent(
        key.slice(recoveryKey(owner, '').length),
      );
      const draft = readRecovery(storage, owner, storedId);
      if (draft && Number.isFinite(Date.parse(draft.updatedAt)))
        found.push({
          key,
          draft,
          ownDocument: key === ownKey || draft.producerId === documentId,
        });
    } catch {
      /* Ignore an incomplete or corrupt recovery record; other copies remain usable. */
    }
  }
  return found
    .sort(
      (a, b) =>
        Number(b.ownDocument) - Number(a.ownDocument) ||
        Date.parse(b.draft.updatedAt) - Date.parse(a.draft.updatedAt) ||
        a.key.localeCompare(b.key),
    )
    .slice(0, 8);
}
export function revisionDifference(before: ContentInput, after: ContentInput) {
  const fields: { path: string; before: string; after: string }[] = [];
  function walk(a: any, b: any, path: string) {
    if (JSON.stringify(a) === JSON.stringify(b)) return;
    const object = (value: unknown) =>
      !!value && typeof value === 'object' && !Array.isArray(value);
    if (
      (object(a) && (object(b) || b === undefined)) ||
      (object(b) && a === undefined)
    ) {
      const previous = a || {},
        next = b || {};
      for (const key of new Set([
        ...Object.keys(previous),
        ...Object.keys(next),
      ]))
        if (key !== 'baseRevision' && key !== 'body')
          walk(previous[key], next[key], path ? `${path}.${key}` : key);
      return;
    }
    fields.push({
      path,
      before:
        a === undefined
          ? '未设置'
          : typeof a === 'string'
            ? a
            : JSON.stringify(a),
      after:
        b === undefined
          ? '未设置'
          : typeof b === 'string'
            ? b
            : JSON.stringify(b),
    });
  }
  walk(before, after, '');
  const a = before.body.split('\n'),
    b = after.body.split('\n');
  let start = 0,
    endA = a.length,
    endB = b.length;
  while (start < endA && start < endB && a[start] === b[start]) start++;
  while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) {
    endA--;
    endB--;
  }
  return {
    fields,
    bodyChanged: before.body !== after.body,
    startLine: start + 1,
    before: a.slice(start, endA).join('\n'),
    after: b.slice(start, endB).join('\n'),
  };
}

// sessionStorage is copied into a new same-origin page that keeps an opener, and
// a duplicated tab inherits it too. A tab id read from storage can therefore
// name two live documents at once, so it is only a hint for finding an earlier
// copy. Ownership of a copy belongs to a document instance id generated fresh on
// every load, which no other live page can guess or inherit.
const hintKey = 'sedge-writing-tab';
export const recoveryRetentionMs = 30 * 24 * 60 * 60 * 1000;

export function recoveryTab(
  storage: Pick<Storage, 'getItem' | 'setItem'>,
): string {
  let id = storage.getItem(hintKey);
  if (!id) {
    id = crypto.randomUUID();
    storage.setItem(hintKey, id);
  }
  return id;
}

// Each live page owns exactly one recovery key for an article. Two pages
// therefore never write to, overwrite, or delete the same copy.
export function documentInstance() {
  return crypto.randomUUID();
}

const LIVE_CHANNEL = 'sedge-writing-live-v1';
type LiveMessage = { type: 'ping' } | { type: 'pong'; id: string };

export interface LiveRegistry {
  /** Ids of the documents that answered a ping within the timeout. */
  liveIds(timeoutMs?: number): Promise<Set<string>>;
  close(): void;
}

// A copy may only be deleted by the page that wrote it, so that a page still
// writing is never robbed of its draft. documentInstance() is a fresh id per
// page load, which means a reload turns the page's own copy into a foreign one
// and left no way to discard it before the retention window expired. Identity
// cannot come from storage: a duplicated tab inherits sessionStorage, so two
// live pages would share an id. Liveness is therefore observed over a
// BroadcastChannel, where every live page answers a ping with its own id.
export function createLiveRegistry(
  documentId: string,
  channelName = LIVE_CHANNEL,
): LiveRegistry {
  const collectors = new Set<(id: string) => void>();
  const timers = new Set<ReturnType<typeof setTimeout>>();
  let channel: BroadcastChannel | null = null;
  try {
    if (typeof BroadcastChannel === 'function')
      channel = new BroadcastChannel(channelName);
  } catch {
    // No channel: liveIds resolves empty and the caller keeps the strict
    // own-document rule, which is the previous behaviour.
    channel = null;
  }
  if (channel) {
    channel.onmessage = (event: MessageEvent) => {
      const data = event.data as LiveMessage | null;
      if (!data || typeof data !== 'object') return;
      if (data.type === 'ping')
        channel?.postMessage({ type: 'pong', id: documentId } satisfies LiveMessage);
      else if (data.type === 'pong' && typeof data.id === 'string')
        for (const collect of collectors) collect(data.id);
    };
  }
  return {
    liveIds(timeoutMs = 200) {
      const active = channel;
      if (!active) return Promise.resolve(new Set<string>());
      return new Promise((resolve) => {
        const found = new Set<string>();
        const collect = (id: string) => {
          found.add(id);
        };
        collectors.add(collect);
        const timer = setTimeout(() => {
          timers.delete(timer);
          collectors.delete(collect);
          resolve(found);
        }, timeoutMs);
        timers.add(timer);
        // A closed channel rejects the post; the timeout still resolves.
        try {
          active.postMessage({ type: 'ping' } satisfies LiveMessage);
        } catch {
          clearTimeout(timer);
          timers.delete(timer);
          collectors.delete(collect);
          resolve(found);
        }
      });
    },
    close() {
      for (const timer of timers) clearTimeout(timer);
      timers.clear();
      channel?.close();
      channel = null;
      collectors.clear();
    },
  };
}

export interface RecoveryCleanup {
  key: string;
  reason: 'duplicate' | 'expired';
}
// A copy is removable without asking when it holds exactly what the current
// document already holds, or when it is older than the retention window. Any
// other copy belongs to another document and is kept until that document
// discards it.
export function prunableCopies(
  storage: Pick<Storage, 'getItem' | 'length' | 'key'>,
  owner: string,
  contentId: string,
  instance: string,
  now: number,
): RecoveryCleanup[] {
  const prefix = recoveryKey(owner, `${contentId}:`),
    ownKey = recoveryKey(owner, `${contentId}:${instance}`),
    own = readRecovery(storage, owner, `${contentId}:${instance}`),
    out: RecoveryCleanup[] = [];
  for (let index = storage.length - 1; index >= 0; index--) {
    const key = storage.key(index);
    if (!key?.startsWith(prefix) || key === ownKey) continue;
    let suffix: string;
    try {
      suffix = decodeURIComponent(key.slice(recoveryKey(owner, '').length));
    } catch {
      continue;
    }
    const draft = readRecovery(storage, owner, suffix);
    if (!draft) continue;
    const updatedAt = Date.parse(draft.updatedAt);
    if (Number.isFinite(updatedAt) && now - updatedAt > recoveryRetentionMs)
      out.push({ key, reason: 'expired' });
    else if (
      own &&
      JSON.stringify(draft.content) === JSON.stringify(own.content) &&
      JSON.stringify(draft.pending) === JSON.stringify(own.pending)
    )
      out.push({ key, reason: 'duplicate' });
  }
  return out;
}

export const metadataLabel = (path: string) =>
  path
    .split('.')
    .map(
      (part) =>
        (
          ({
            title: '标题',
            path: '公开路径',
            format: '正文格式',
            excerpt: '摘要',
            tags: '标签',
            categories: '分类',
            cover: '封面',
            publishedAt: '显示发布时间',
            commentEnabled: '允许留言',
            license: '内容许可',
            features: '内容设置',
            seo: '搜索展示',
            description: '搜索描述',
            canonical: '规范网址',
            noindex: '不收录',
            pinned: '置顶',
            authorId: '作者',
            locale: '语言',
            translationKey: '语言版本组',
            template: '页面模板',
            sourceName: '原作者',
            sourceUrl: '原文链接',
            notice: '阅读提示',
            thumbnail: '缩略图',
            share: '分享',
            donate: '支持入口',
            summary: '阅读摘要',
            link: '友链',
            photos: '照片',
            url: '网址',
            group: '分组',
            logo: '标志',
          }) as Record<string, string>
        )[part] || part,
    )
    .join(' / ');
