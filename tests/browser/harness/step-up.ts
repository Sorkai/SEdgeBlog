import { createHash } from 'node:crypto';
import { DatabaseSync } from 'node:sqlite';
import { databasePath } from './instance.ts';
import type { BrowserContext } from './playwright-api.ts';

/**
 * Age the current browser session's step-up window so the real server refuses a
 * sensitive request.
 *
 * The core accepts a password login's own authentication as step-up
 * verification for five minutes (internal/security RequireStepUp), so an owner
 * who leaves the workbench open longer than that must be challenged again.
 * Waiting five real minutes would make the journey slow and non-deterministic,
 * so the stored timestamp is aged instead of the clock being moved: same server
 * decision, fixed input, no application code involved.
 */
export async function ageStepUp(
  context: BrowserContext,
  ageMs = 10 * 60 * 1000,
): Promise<{ agedSessions: number; agedAt: string }> {
  const cookies = await context.cookies();
  const tokens = cookies
    .filter((cookie) => cookie.name === 'sedge_session' && cookie.value)
    .map((cookie) => cookie.value);
  if (!tokens.length)
    throw new Error(
      'no session cookie in this browser context; sign in before ageing the step-up window',
    );
  const agedAt = new Date(Date.now() - ageMs).toISOString();
  // The core stores SHA-256 hex of the session cookie, so the fixture can use
  // Node's own crypto instead of importing server code.
  const hash = (token: string) =>
    createHash('sha256').update(token).digest('hex');
  const db = new DatabaseSync(databasePath);
  try {
    const statement = db.prepare(
      'UPDATE session_security SET step_up_time=? WHERE token_hash=?',
    );
    let agedSessions = 0;
    for (const token of tokens) {
      agedSessions += Number(statement.run(agedAt, hash(token)).changes ?? 0);
    }
    if (!agedSessions)
      throw new Error(
        'the browser session has no security record; the fixture and the core disagree',
      );
    return { agedSessions, agedAt };
  } finally {
    db.close();
  }
}
