import type { PendingPublication } from './publication-operations';
import { publicationStore } from './publication-operations';

export interface PublicationReceipt {
  operationId: string;
  releaseId: string;
  generation: number;
  resolved: true;
}
export interface PublicationRequest {
  selections: { id: string; revision: number }[];
  targets?: string[];
  reason?: string;
}
export class UnresolvedPublicationError extends Error {
  constructor(
    public operationId: string,
    cause?: unknown,
  ) {
    const detail =
      cause instanceof Error && cause.message ? `（${cause.message}）` : '';
    super(
      `发布结果尚未确认${detail}。请在发布记录中核对该操作号，不要直接重新发布，以免产生重复任务。`,
      cause !== undefined ? { cause } : undefined,
    );
  }
}
export interface PublicationQueueDeps {
  storage: Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;
  send: <T>(path: string, method: string, body: unknown) => Promise<T>;
  api: <T>(path: string) => Promise<T>;
  owner: () => string;
  newOperationId: () => string;
  // A lost response and a server-side failure are the cases where the request may
  // already have committed, so only those are re-read from a receipt. A rejected
  // request is reported as-is so the author can correct it.
  isUnknownResult: (error: unknown) => boolean;
  // Only HTTP 404 means the server holds no receipt; 401/403 must keep pending
  // state so the operator does not mistakenly resend an unconfirmed publish.
  isNotFound: (error: unknown) => boolean;
}

function isExplicitRejection(error: unknown): boolean {
  const status = (error as { status?: unknown } | null)?.status;
  // 409 (e.g. OVERRIDE_REASON_REQUIRED) intentionally stays pending per
  // publication-recovery.test.ts so the author can resolve and reconcile.
  return status === 400 || status === 422;
}

export function createPublicationQueue(deps: PublicationQueueDeps) {
  const store = () => publicationStore(deps.storage, deps.owner());
  const readReceipt = async (
    operationId: string,
  ): Promise<PublicationReceipt | null> => {
    try {
      return await deps.api<PublicationReceipt>(
        `/admin/publish-operations/${encodeURIComponent(operationId)}`,
      );
    } catch (error) {
      if (deps.isNotFound(error)) return null;
      throw new UnresolvedPublicationError(operationId, error);
    }
  };
  return {
    readReceipt,
    pending: () => store().read(),
    forget: (operationId: string) => store().forget(operationId),
    // An unknown result is never retried with a fresh operation id: that is
    // exactly the case that creates a duplicate release. The original receipt is
    // re-read instead, and an absent receipt leaves the operation pending.
    async queue(
      request: PublicationRequest,
      context: string,
    ): Promise<PublicationReceipt> {
      const owner = deps.owner();
      const operationId = deps.newOperationId();
      store().remember({
        operationId,
        owner,
        context,
        request,
        createdAt: new Date().toISOString(),
      });
      try {
        const receipt = await deps.send<PublicationReceipt>(
          '/admin/publish',
          'POST',
          { operationId, ...request },
        );
        store().forget(operationId);
        return receipt;
      } catch (error) {
        if (!deps.isUnknownResult(error)) {
          if (isExplicitRejection(error)) store().forget(operationId);
          throw error;
        }
        const recovered = await readReceipt(operationId);
        if (recovered) {
          store().forget(operationId);
          return recovered;
        }
        throw new UnresolvedPublicationError(operationId);
      }
    },
  };
}
export type PublicationQueue = ReturnType<typeof createPublicationQueue>;
export type { PendingPublication };
