import { z } from 'zod';

/**
 * The update channel is a single image reference on CNB. There is no signed
 * feed, channel or mirror to model: the sidecar lists `vX.Y.Z` tags from the
 * registry and the core only relays what the sidecar reports.
 */
export const stableTag = /^v[0-9]+\.[0-9]+\.[0-9]+$/;

export const UpdateStateSchema = z.enum([
  'idle',
  'checking',
  'pulling',
  'backing-up',
  'restarting',
  'succeeded',
  'rolled_back',
  'failed',
]);
export type UpdateState = z.infer<typeof UpdateStateSchema>;

export const UpdateRunSchema = z
  .object({
    id: z.string().min(1).max(160),
    state: UpdateStateSchema,
    from: z.string().max(100),
    to: z.string().max(100),
    backupPath: z.string().max(2000).default(''),
    message: z.string().max(2000).default(''),
    startedAt: z.string().max(64),
    finishedAt: z.string().max(64).nullable().default(null),
  })
  .strict();
export type UpdateRun = z.infer<typeof UpdateRunSchema>;

export const UpdateStatusSchema = z
  .object({
    managed: z.boolean(),
    current: z.string().max(100),
    repository: z.string().max(300),
    latest: z.string().max(100).nullable().default(null),
    available: z.boolean().default(false),
    checkedAt: z.string().max(64).nullable().default(null),
    run: UpdateRunSchema.nullable().default(null),
    message: z.string().max(2000).default(''),
  })
  .strict();
export type UpdateStatus = z.infer<typeof UpdateStatusSchema>;

export const UpdateApplyInputSchema = z
  .object({ tag: z.string().regex(stableTag) })
  .strict();
export type UpdateApplyInput = z.infer<typeof UpdateApplyInputSchema>;
