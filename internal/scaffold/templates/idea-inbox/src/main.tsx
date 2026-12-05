import { useCallback, useEffect, useRef, useState } from 'react';
import { Button, Screen, Text, VStack } from '@smush/react';
import { db, haptics, outbox, voice } from '@smush/sdk';
import type { ReactElement } from 'react';

/**
 * Idea Inbox — the §9.1 flow, done properly (EX-01, AC-10, AC-11).
 *
 * start → make sure the `ideas` collection exists, and learn the field list the device
 * really stores it with → tap → dictate → insert (stamped with the device clock where the
 * stored schema has the stamp) → success haptic → durable outbox entry for the `research`
 * job. Acknowledgement
 * is never presented as remote completion: the offline case says
 * `Saved; queued`, the accepted case says `Saved; submitted`. A failure before
 * the insert says `Not saved: CODE`; a failure after it says
 * `Saved; sync failed: CODE` — the row is on the device either way.
 */

const COLLECTION = 'ideas';
const ORDER_FIELD = 'createdAt';
const MAX_ROWS = 5;

/** The declaration shape `db.createCollection` takes. */
type CreateArgs = Parameters<typeof db.createCollection>[0];

interface IdeaRow {
  text?: string;
  status?: string;
  createdAt?: string;
}

/**
 * The declaration sent at start. `createdAt` is indexed (it is what `refresh` sorts on) but
 * deliberately NOT required: K-03 registers no ALTER or migration call, so an installed
 * collection keeps the field list it was created with forever, and a device whose `ideas` came
 * from an earlier build of this example has rows no required stamp could ever be added to.
 */
const IDEAS_DECL = {
  name: COLLECTION,
  primaryKey: 'id',
  fields: {
    id: { type: 'string', indexed: true },
    text: { type: 'string', required: true },
    status: { type: 'string' },
    // The capture stamp, and the index `refresh()` sorts on, on collections that have it.
    createdAt: { type: 'datetime', indexed: true },
  },
} satisfies CreateArgs;

export default function IdeaInbox(): ReactElement {
  const [status, setStatus] = useState('Loading');
  const [ideas, setIdeas] = useState<IdeaRow[]>([]);
  const [ready, setReady] = useState(false);
  /** Ref guard: the committed tree a tap arrives at may still show an enabled button. */
  const busy = useRef(true);
  /**
   * Whether the device's stored `ideas` collection really has `createdAt`, and so is a schema
   * this app may stamp and sort by. Decided once at start by `ensureIdeas()`; a collection an
   * earlier build created keeps its original field list (K-03 has no ALTER).
   */
  const stamp = useRef(false);

  useEffect(() => {
    void (async () => {
      try {
        stamp.current = await ensureIdeas();
        await refresh(setIdeas, stamp);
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
      // The stamp goes on only when the stored schema declares the field: every host answers
      // INVALID_ARGUMENT for an undeclared record field, so stamping a legacy collection would
      // turn a working device into one that cannot save at all.
      const record: Record<string, string> = { text, status: 'captured' };
      if (stamp.current) record[ORDER_FIELD] = nowIso();
      const ideaId = await db.insert(COLLECTION, record);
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
      await refresh(setIdeas, stamp);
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

/**
 * Declares the collection and reports whether the device can carry the `createdAt` stamp.
 * An existing collection is fine (CONFLICT, K-03) but its field list is frozen: the registry
 * has no ALTER, so the only way to learn what an installed `ideas` actually stores is to ask
 * for it (`db.collections`) and then read inside that schema. A probe that cannot be answered
 * is read as "no stamp": an unstamped row is accepted by every schema, a stamp written into a
 * collection without the field is refused by every host.
 *
 * @returns true when the stored schema has `createdAt` and the list may be ordered by it.
 */
async function ensureIdeas(): Promise<boolean> {
  try {
    await db.createCollection(IDEAS_DECL);
    return true;
  } catch (err: unknown) {
    if (codeOf(err) !== 'CONFLICT') throw err;
  }
  try {
    const stored = (await db.collections()).find((row) => row.name === COLLECTION);
    return (stored?.fields ?? []).some((field) => field.name === ORDER_FIELD);
  } catch {
    return false;
  }
}

/**
 * At most MAX_ROWS rows (watch-friendly), newest first where the device supports it. `db.query`
 * has no implicit order: a host returns rows in its own storage order, so the screen asks for
 * the registry's ordering clause (`db.query.input.orderBy`, `dir: 'desc'`) rather than assuming
 * the newest idea is last. A collection created before `createdAt` existed answers
 * INVALID_ARGUMENT for the unknown field (preview `providers/db.ts:400`, Android
 * `AppCollectionsSqlite.kt:278`, Apple `AppCollections.swift:282`), so the read falls back to
 * storage order once and stops stamping: a list in device order beats a screen that says
 * `Not saved: INVALID_ARGUMENT` and saves nothing.
 */
async function refresh(set: (rows: IdeaRow[]) => void, stamp: { current: boolean }): Promise<void> {
  if (!stamp.current) {
    set(await page({ limit: MAX_ROWS }));
    return;
  }
  try {
    set(await page({ orderBy: [{ field: ORDER_FIELD, dir: 'desc' }], limit: MAX_ROWS }));
  } catch (err: unknown) {
    // The clause is the only variable input here, so INVALID_ARGUMENT can only mean the device
    // has no such field: forget the stamp and read the rows the device does have.
    if (codeOf(err) !== 'INVALID_ARGUMENT') throw err;
    stamp.current = false;
    set(await page({ limit: MAX_ROWS }));
  }
}

/** One `db.query` page of `ideas`, flattened to the rows the screen renders. */
async function page(opts: { orderBy?: { field: string; dir: 'desc' }[]; limit: number }): Promise<IdeaRow[]> {
  const result = await db.query<{ records?: IdeaRow[] }>(COLLECTION, opts);
  return result.records ?? [];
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
