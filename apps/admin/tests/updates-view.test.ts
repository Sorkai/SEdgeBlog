import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as vue from 'vue';

async function harness(options: {
  confirmResult?: boolean | Promise<boolean>;
  initialStatus?: Record<string, unknown>;
} = {}) {
  const path = new URL('../src/views/Updates.vue', import.meta.url);
  const raw = await readFile(path, 'utf8');
  const source = raw.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1];
  const code = ts.transpileModule(
    source +
      '\nObject.assign(exports,{state,error,busy,message,polling,running,load,check,apply});',
    {
      compilerOptions: {
        target: ts.ScriptTarget.ES2023,
        module: ts.ModuleKind.CommonJS,
      },
    },
  ).outputText;

  const req = createRequire(path);
  const exports: any = {};
  const scope = vue.effectScope();
  const session = vue.ref({ role: 'owner', csrfToken: 'synthetic-csrf' });
  const writes: Array<{ p: string; m: string; b: any }> = [];
  const mounted: Array<() => unknown> = [];
  const unmounted: Array<() => unknown> = [];
  const clearedIntervals: number[] = [];
  let nextTimerId = 1;
  let confirmCalls = 0;

  let statusPayload: Record<string, unknown> = options.initialStatus ?? {
    managed: true,
    current: 'v1.0.0',
    latest: 'v1.1.0',
    updateAvailable: true,
    checkedAt: '2026-11-30T00:00:00Z',
    run: { id: 'idle-run', target: '', state: 'idle' },
  };

  scope.run(() =>
    runInNewContext(code, {
      exports,
      require: (name: string) =>
        name === 'vue'
          ? {
              ...vue,
              onMounted: (fn: () => unknown) => mounted.push(fn),
              onBeforeUnmount: (fn: () => unknown) => unmounted.push(fn),
            }
          : name.endsWith('/api')
            ? {
                session,
                dateText: (v: string) => v,
                api: async () => statusPayload,
                send: async (p: string, m: string, b: any) => {
                  writes.push({ p, m, b });
                  return { id: 'run-1', target: b?.tag ?? '', state: 'pulling' };
                },
              }
            : name.endsWith('/confirmation')
              ? {
                  confirmAction: async () => {
                    confirmCalls += 1;
                    return options.confirmResult ?? false;
                  },
                }
              : name.endsWith('.vue')
                ? {}
                : req(name),
      document: { hidden: false },
      setInterval: () => nextTimerId++,
      clearInterval: (id?: number) => {
        if (id !== undefined) clearedIntervals.push(id);
      },
      Error,
      Promise,
    }),
  );

  for (const fn of mounted) await fn();

  return {
    ...exports,
    writes,
    clearedIntervals,
    confirmCalls: () => confirmCalls,
    setStatus: (next: Record<string, unknown>) => {
      statusPayload = next;
    },
    unmount: () => {
      for (const fn of unmounted) fn();
      scope.stop();
    },
  };
}

test('Updates.vue awaits confirmAction and aborts POST when cancelled', async () => {
  const h = await harness({ confirmResult: Promise.resolve(false) });
  try {
    assert.equal(h.running.value, false);
    assert.equal(h.polling.value, undefined);
    await h.apply();
    assert.equal(h.confirmCalls(), 1);
    assert.equal(h.writes.length, 0);
  } finally {
    h.unmount();
  }
});

test('Updates.vue starts update when confirmed and stops polling on unmount', async () => {
  let resolveConfirm!: (ok: boolean) => void;
  const confirmPromise = new Promise<boolean>((resolve) => {
    resolveConfirm = resolve;
  });
  const h = await harness({ confirmResult: confirmPromise });
  try {
    const pending = h.apply();
    // Before confirmation resolves, no update request may be sent.
    assert.equal(h.writes.length, 0);
    h.setStatus({
      managed: true,
      current: 'v1.0.0',
      latest: 'v1.1.0',
      updateAvailable: true,
      checkedAt: '2026-11-30T00:00:00Z',
      run: { id: 'run-1', target: 'v1.1.0', state: 'pulling' },
    });
    resolveConfirm(true);
    await pending;
    assert.equal(h.writes.length, 1);
    assert.equal(h.writes[0].p, '/admin/updates/apply');
    assert.notEqual(h.polling.value, undefined);
    const activeTimer = h.polling.value;
    h.unmount();
    assert.ok(h.clearedIntervals.includes(activeTimer));
  } finally {
    h.unmount();
  }
});
