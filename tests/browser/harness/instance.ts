import { mkdir } from 'node:fs/promises';
import { join } from 'node:path';
import {
  ownerPassword,
  ownerUsername,
  repositoryRoot,
  runtimeRoot,
} from './paths.ts';

export const databasePath = join(runtimeRoot, 'blog.sqlite');
export const dataPath = join(runtimeRoot, 'data');

export const instanceEnvironment = () => ({
  SEDGE_DB: databasePath,
  SEDGE_DATA_DIR: dataPath,
  // The background worker would race the suite for the same SQLite file and
  // publish nothing the browser journeys read.
  SEDGE_DISABLE_WORKER: '1',
  SEDGE_CODE_ROOT: repositoryRoot,
  SEDGE_E2E_SEED: '1',
  SEDGE_E2E_USERNAME: ownerUsername,
  SEDGE_E2E_PASSWORD: ownerPassword,
});

// Storage, cloud and mail variables must not leak in from a developer's shell:
// the suite talks to loopback only and must never reach a real bucket or a
// production instance. The deny list mirrors tests/installation-console-smoke.py.
const denied = [
  'SEDGE_',
  'OSS_',
  'AWS_',
  'CLOUDFLARE_',
  'EDGEONE_',
  'COS_',
  'TENCENT_',
  'SMTP_',
  'ALLOWED_ORIGINS',
  'TRUST_PROXY',
];

export const cleanEnvironment = (extra: Record<string, string> = {}) => {
  const out: Record<string, string> = {};
  for (const [key, value] of Object.entries(process.env)) {
    if (denied.some((prefix) => key.startsWith(prefix))) continue;
    if (value !== undefined) out[key] = value;
  }
  for (const [key, value] of Object.entries({
    NODE_ENV: 'test',
    ...instanceEnvironment(),
    ...extra,
  }))
    out[key] = value;
  return out;
};

/**
 * Prepare the disposable runtime directory.
 *
 * The owner account itself is created by the core's own `setup` command inside
 * `tools/e2e/core.sh`, before the server starts: the Go core takes an exclusive
 * instance lock, so seeding an already running instance from the test runner
 * would be a race, not a setup step.
 */
export async function seedInstance() {
  await mkdir(dataPath, { recursive: true, mode: 0o700 });
  await mkdir(join(runtimeRoot, 'bin'), { recursive: true, mode: 0o700 });
  return { databasePath, dataPath };
}
