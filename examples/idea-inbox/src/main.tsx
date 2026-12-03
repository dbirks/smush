import { useCallback, useEffect, useRef, useState } from 'react';
import { Button, Screen, Text, VStack } from '@smush/react';
import { db, haptics, outbox, voice } from '@smush/sdk';
import type { ReactElement } from 'react';

/**
 * Idea Inbox — the §9.1 flow, done properly (EX-01, AC-10, AC-11).
 *
 * start → make sure the `ideas` collection exists → tap → dictate → insert →
 * success haptic → durable outbox entry for the `research` job. Acknowledgement
 * is never presented as remote completion: the offline case says
 * `Saved; queued`, the accepted case says `Saved; submitted`.
 */

const COLLECTION = 'ideas';
const MAX_ROWS = 5;

interface IdeaRow {
  text?: string;
  status?: string;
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
      const ideaId = await db.insert(COLLECTION, { text, status: 'captured' });
      setStatus('Saved');
      await haptics.play('success');
      setStatus(await queueResearch(ideaId, text));
      await refresh(setIdeas);
    } catch (err: unknown) {
      // Failure is reported before any success haptic: nothing was saved.
      setStatus(`Not saved: ${codeOf(err)}`);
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
      },
    });
  } catch (err: unknown) {
    if (codeOf(err) !== 'CONFLICT') throw err;
  }
}

/** Newest first, at most MAX_ROWS rows (watch-friendly). */
async function refresh(set: (rows: IdeaRow[]) => void): Promise<void> {
  const result = await db.query<{ records?: IdeaRow[] }>(COLLECTION, { limit: MAX_ROWS });
  set(result.records ?? []);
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

/** Registry error codes surface as `Not saved: CODE` (SDK-04). */
function codeOf(err: unknown): string {
  return typeof err === 'object' && err !== null && 'code' in err ? String((err as { code: unknown }).code) : 'INTERNAL';
}
