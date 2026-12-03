import { HttpError, json } from '@smush/server';
import type { BackendContext, BackendRequest, BackendResponse } from '@smush/server';

/**
 * Backend Demo (EX-01): one WASM-JS HTTP handler, `handle(request, ctx)`, with
 * the app's own key/value store as its only persistence. No wall clock, no
 * random numbers, no Node or browser APIs: ids come from a counter kept under
 * `seq`, so two runs over the same store produce the same ids.
 *
 * Routes:
 *   POST /notes  { text }   -> 200 { id }
 *   GET  /notes             -> 200 { notes: [{ id, text }] }
 *   anything else           -> 404 { error }   (400 when text is missing)
 */
const MAX_NOTES = 100;

export async function handle(request: BackendRequest, ctx: BackendContext): Promise<BackendResponse> {
  try {
    const path = request.path.split('?')[0] ?? request.path;
    if (request.method === 'POST' && path === '/notes') {
      return await createNote(request, ctx);
    }
    if (request.method === 'GET' && path === '/notes') {
      return await listNotes(ctx);
    }
    throw new HttpError(404, 'Not found');
  } catch (err) {
    if (err instanceof HttpError) {
      return json(err.status, { error: err.message });
    }
    throw err;
  }
}

async function createNote(request: BackendRequest, ctx: BackendContext): Promise<BackendResponse> {
  const body = request.body as { text?: unknown } | undefined;
  const text = typeof body?.text === 'string' ? body.text.trim() : '';
  if (text === '') {
    throw new HttpError(400, 'text is required');
  }
  const seq = Number(await ctx.db.get('seq')) || 0;
  const id = `note-${String(seq + 1).padStart(4, '0')}`;
  await ctx.db.set(id, { id, text });
  await ctx.db.set('seq', seq + 1);
  ctx.log('info', `created ${id}`);
  return json(200, { id });
}

async function listNotes(ctx: BackendContext): Promise<BackendResponse> {
  const keys = await ctx.db.list('note-', MAX_NOTES);
  const rows = await Promise.all(keys.map((key: string) => ctx.db.get(key)));
  const notes = rows.filter((row: unknown): row is { id: string; text: string } => typeof row === 'object' && row !== null);
  return json(200, { notes });
}
