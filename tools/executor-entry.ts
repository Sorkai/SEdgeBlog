// Runs one build/render/theme-inspect job inside the core container.
//
// The core starts this file per task and waits for it to exit; nothing here is
// resident. Work files live under SEDGE_EXECUTOR_WORK (a directory below the
// core's /data/tmp tree) and stdout carries the single output blob.
import { bodyMediaReferences } from '../packages/render/src/media-references.ts';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { receiveExecutorInput, sendExecutorOutput } from './executor-io.ts';
import {
  RUNTIME_NODE_VERSION,
  runtimeDigest,
  installThemeArchive,
  ThemeError,
} from '../packages/theme-tools/src/index.ts';
import {
  validateBuildInput,
  executeSiteBuild,
  collectArtifact,
  validateArtifactFiles,
} from '../packages/theme-tools/src/build.ts';
import { writeZip } from '../packages/theme-tools/src/zip.ts';
import { renderContent } from '../packages/render/src/index.ts';

/**
 * Best effort: the kernel may refuse (no procfs, unprivileged user, read-only
 * proc). That is not a reason to fail a task; the single-slot queue, input
 * limits and timeout are the real protection.
 */
async function lowerOomPriority() {
  try {
    await writeFile('/proc/self/oom_score_adj', '500', { encoding: 'utf8' });
  } catch {
    // Deliberately ignored.
  }
}

async function main() {
  if (process.argv[2] === '--describe' && process.argv.length === 3) {
    const release = JSON.parse(
      await readFile(new URL('./release.json', import.meta.url), 'utf8'),
    );
    if (
      !release ||
      !/^(development|[0-9]+\.[0-9]+\.[0-9]+(?:-rc\.[0-9]+)?)$/.test(
        release.releaseVersion,
      ) ||
      !/^(unknown|[a-f0-9]{40})$/.test(release.commit)
    )
      throw new Error('EXECUTOR_RELEASE_INVALID');
    if (process.versions.node !== RUNTIME_NODE_VERSION)
      throw new Error('EXECUTOR_RUNTIME_INVALID');
    process.stdout.write(
      JSON.stringify({
        schemaVersion: 2,
        releaseVersion: release.releaseVersion,
        commit: release.commit,
        runtimeDigest: runtimeDigest(),
        nodeVersion: process.versions.node,
        profile: 'astro-static-v1',
        architecture: process.arch,
      }),
    );
    return;
  }
  if (process.argv.length > 2) throw new Error('EXECUTOR_RUNTIME_INVALID');
  // The exact Node patch is an image property, asserted once by `--describe`
  // when the core starts. Enforcing it per task would reject a developer
  // checkout (or a rebuilt image) whose patch level differs by a day, while
  // telling the operator nothing they cannot read from /health.
  await lowerOomPriority();
  const work = process.env.SEDGE_EXECUTOR_WORK || '/work';
  const manifest = await receiveExecutorInput(
    process.stdin,
    join(work, 'input'),
  );
  const output = join(work, 'result');
  await mkdir(work, { recursive: true, mode: 0o700 });
  if (manifest.kind === 'render') {
    const input = JSON.parse(
      await readFile(join(work, 'input', 'render.json'), 'utf8'),
    );
    if (
      !['markdown', 'html'].includes(input.format) ||
      typeof input.body !== 'string' ||
      Array.from(input.body).length > 2_000_000
    )
      throw new Error('EXECUTOR_RENDER_INPUT');
    await writeFile(
      output,
      JSON.stringify(
        input.operation === 'media-references'
          ? {
              urls: [...bodyMediaReferences(input.format, input.body)],
            }
          : await renderContent(input.format, input.body, {
              siteUrl: input.siteUrl,
              mediaManifest: input.mediaManifest,
            }),
      ),
      { flag: 'wx', mode: 0o600 },
    );
  } else if (manifest.kind === 'theme-inspect') {
    const theme = await installThemeArchive(
      await readFile(join(work, 'input', 'theme.zip')),
      join(work, 'themes'),
    );
    await writeFile(
      output,
      JSON.stringify({
        schemaVersion: 1,
        packageDigest: theme.packageDigest,
        manifest: theme.manifest,
        settingsSchema: theme.settingsSchema,
        runtimeDigest: runtimeDigest(),
      }),
      { flag: 'wx', mode: 0o600 },
    );
  } else if (manifest.kind === 'build') {
    const bundle = JSON.parse(
      await readFile(join(work, 'input', 'bundle.json'), 'utf8'),
    );
    validateBuildInput(bundle);
    const theme = await installThemeArchive(
      await readFile(join(work, 'input', 'theme.zip')),
      join(work, 'themes'),
    );
    const result = await executeSiteBuild(
      bundle,
      theme.directory,
      join(work, 'job'),
    );
    const files = await collectArtifact(result.directory);
    validateArtifactFiles(files, bundle);
    await writeFile(output, writeZip(files, true), {
      flag: 'wx',
      mode: 0o600,
    });
  } else throw new Error('EXECUTOR_INPUT_KIND');
  await sendExecutorOutput(output, process.stdout);
}
main().catch((error: unknown) => {
  // Never serialize native errors, input data or environment into task logs.
  const code = error instanceof ThemeError ? error.code : 'EXECUTOR_FAILED';
  process.stderr.write(JSON.stringify({ error: { code } }) + '\n');
  process.exitCode = 1;
});
