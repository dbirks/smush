import { defineJobs } from '@smush/server';
import type { JobHandler } from '@smush/server';

/**
 * Idea Inbox (EX-01) research job (J-01, ARCHITECTURE §12): the deterministic
 * stand-in for the follow-up work queued by the UI. Input is {ideaId, text};
 * the result is {ideaId, summary, words} where summary is the first 80 chars
 * of the trimmed text and words its word count. The result is written to the
 * app store under `research/<ideaId>` and returned — replaying the same
 * submission (safe_to_retry = true) writes the same key with the same value,
 * so it is idempotent by construction. No wall clock, no random, no network.
 */

const SUMMARY_CHARS = 80;

const research: JobHandler = async (raw, ctx) => {
  const input = raw as { ideaId?: unknown; text?: unknown } | null;
  const ideaId = typeof input?.ideaId === 'string' ? input.ideaId : '';
  const text = typeof input?.text === 'string' ? input.text.trim() : '';
  if (ideaId === '' || text === '') {
    // Bad input will not get better on retry: non-retryable INTERNAL.
    const err = new Error('invalid research input: ideaId and non-empty text are required');
    (err as Error & { retryable: boolean }).retryable = false;
    throw err;
  }
  const summary = text.slice(0, SUMMARY_CHARS);
  const words = text.split(/\s+/).length;
  const result = { ideaId, summary, words };
  await ctx.db.set(`research/${ideaId}`, result);
  ctx.log('info', `researched ${ideaId} (${words} words)`);
  return result;
};

export const jobs = defineJobs({ research });
