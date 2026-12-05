import { useCallback, useEffect, useRef, useState } from 'react';
import { Button, Screen, Text, VStack } from '@smush/react';
import { db, haptics, outbox, voice } from '@smush/sdk';
import type { ReactElement } from 'react';

/**
 * Idea Inbox — the §9.1 flow, done properly (EX-01, AC-10, AC-11).
 *
 * start → make sure the `ideas` collection exists → tap → dictate → insert (stamped
 * with the device clock) → success haptic → durable outbox entry for the `research`
 * job. Acknowledgement
 * is never presented as remote completion: the offline case says
 * `Saved; queued`, the accepted case says `Saved; submitted`. A failure before
 * the insert says `Not saved: CODE`; a failure after it says
 * `Saved; sync failed: CODE` — the row is on the device either way.
 */

const COLLECTION = 'ideas';
const MAX_ROWS = 5;

interface IdeaRow {
  text?: string;
  status?: string;
  createdAt?: string;
}

export default function IdeaInbox(): ReactElement {
  const [status, setStatus] = useState('Loading');
  const [ideas, setIdeas] = useState<IdeaRow[]>([]);
  const [ready, setReady] = useState(false);
  /** Ref guard: the committed tree a tap arrives at may still show an enabled button. */
  const busy = useRef(true);

  useEffect(() => {
    void (async () => {
      try {
        await ensureIdeas();
        await refresh(setIdeas);
        setStatus('Ready');
      } catch (err: unknown) {
        setStatus(`Not saved: ${codeOf(err)}`);
      } finally {
        busy.current = false;
        setReady(true);
      }
    })();
  }, []);

  const capture = useCallback(async () => {
    if (busy.current) return;
    busy.current = true;
    setStatus('Dictating…');
    // `saved` decides the failure copy: before the insert nothing was saved, after
    // it the row is in the local database and only the queue/refresh leg failed.
    let saved = false;
    try {
      const spoken = await voice.dictate({ mode: 'capture' });
      if (spoken.cancelled) {
        setStatus('Cancelled');
        return;
      }
      const text = (spoken.text ?? '').trim();
      if (text === '') {
        setStatus('Nothing heard');
        return;
      }
      const ideaId = await db.insert(COLLECTION, { text, status: 'captured', createdAt: nowIso() });
      saved = true;
      setStatus('Saved');
      await haptics.play('success');
      // A refused enqueue is a sync failure, not a lost idea: the row is already in the
      // local database, so the refusal copy goes on screen AND the list refreshes — the
      // committed UI never lags the device's own ideas.
      let ack: string;
      try {
        ack = await queueResearch(ideaId, text);
      } catch (err: unknown) {
        ack = `Saved; sync failed: ${codeOf(err)}`;
      }
      setStatus(ack);
      await refresh(setIdeas);
    } catch (err: unknown) {
      setStatus(saved ? `Saved; sync failed: ${codeOf(err)}` : `Not saved: ${codeOf(err)}`);
    } finally {
      busy.current = false;
    }
  }, []);

  return (
    <Screen title="Ideas">
      <VStack spacing={12} alignment="center">
        <Text testId="status" style={{ fontSize: 'caption', color: 'textSecondary' }}>
          {status}
        </Text>
        <Button testId="capture" label="Capture idea" disabled={!ready} onPress={() => { void capture(); }} />
        {ideas.slice(0, MAX_ROWS).map((idea, index) => (
          <Text testId={`idea-${index}`} key={`idea-${index}`} lineLimit={2}>
            {idea.text ?? ''}
          </Text>
        ))}
      </VStack>
    </Screen>
  );
}

/** Declares the collection; an existing one (CONFLICT) is fine (K-03). */
async function ensureIdeas(): Promise<void> {
  try {
    await db.createCollection({
      name: COLLECTION,
      primaryKey: 'id',
      fields: {
        id: { type: 'string', indexed: true },
        text: { type: 'string', required: true },
        status: { type: 'string' },
        // The capture stamp every row carries, and the index `refresh()` sorts on.
        createdAt: { type: 'datetime', indexed: true, required: true },
      },
    });
  } catch (err: unknown) {
    if (codeOf(err) !== 'CONFLICT') throw err;
  }
}

/**
 * Newest first, at most MAX_ROWS rows (watch-friendly). `db.query` has no implicit order: a
 * host returns rows in its own storage order, so the screen asks for the registry's ordering
 * clause (`db.query.input.orderBy`, `dir: 'desc'`) instead of assuming the newest idea is last.
 */
async function refresh(set: (rows: IdeaRow[]) => void): Promise<void> {
  const result = await db.query<{ records?: IdeaRow[] }>(COLLECTION, {
    orderBy: [{ field: 'createdAt', dir: 'desc' }],
    limit: MAX_ROWS,
  });
  set(result.records ?? []);
}

/** RFC 3339 UTC stamp from the device clock; the `createdAt` datetime field's registry pattern. */
function nowIso(): string {
  return new Date().toISOString();
}

/**
 * Queue the durable `research` submission through the outbox, so an offline
 * device keeps the work and replays it under the same idempotency key (AC-11).
 */
async function queueResearch(ideaId: string, text: string): Promise<string> {
  const entry = await outbox.enqueue({
    operation: 'jobs.submit',
    payload: { type: 'research', input: { ideaId, text } },
    idempotencyKey: ideaId,
  });
  return entry.status === 'delivered' ? 'Saved; submitted' : 'Saved; queued';
}

/** Registry error codes surface as `Not saved: CODE` / `Saved; sync failed: CODE` (SDK-04). */
function codeOf(err: unknown): string {
  return typeof err === 'object' && err !== null && 'code' in err ? String((err as { code: unknown }).code) : 'INTERNAL';
}
