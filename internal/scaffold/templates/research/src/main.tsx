import { useCallback, useEffect, useRef, useState } from 'react';
import { Button, Screen, Text, TextInput, VStack, useLifecycle } from '@smush/react';
import { jobs } from '@smush/sdk';
import type { ReactElement } from 'react';

// The guest realm provides controlled timers and no DOM lib (§6.1), so the app
// declares the two host timer functions it uses.
declare function setTimeout(handler: () => void, timeout?: number): number;
declare function clearTimeout(handle: number): void;

/** Poll interval while the app is in the foreground (spec: 2 s). */
const POLL_MS = 2000;
const TERMINAL = ['succeeded', 'failed', 'cancelled', 'blocked'];

interface JobView {
  id: string;
  state: string;
  detail: string;
}

/**
 * Research (EX-01): submit a durable job, then poll it while foregrounded.
 * The default server-side provider is a fake and nothing here implies an
 * autonomous agent — see README.
 */
export default function Research(): ReactElement {
  const [topic, setTopic] = useState('');
  const [job, setJob] = useState<JobView | undefined>(undefined);
  const [foreground, setForeground] = useState(true);
  const submissions = useRef(0);
  const busy = useRef(false);

  useLifecycle(phase => {
    setForeground(phase === 'start' || phase === 'resume');
  });

  const submit = useCallback(async () => {
    if (busy.current || topic.trim() === '') return;
    busy.current = true;
    submissions.current += 1;
    try {
      const submitted = await jobs.submit({
        type: 'research',
        input: { text: topic.trim() },
        idempotencyKey: `research-${String(submissions.current).padStart(6, '0')}`,
      });
      setJob({ id: submitted.id, state: submitted.state, detail: '' });
    } catch (err: unknown) {
      setJob({ id: '', state: 'not submitted', detail: `Not submitted: ${codeOf(err)}` });
    } finally {
      busy.current = false;
    }
  }, [topic]);

  // One outstanding poll at a time; nothing runs while suspended (R-04).
  useEffect(() => {
    if (job === undefined || job.id === '' || !foreground || TERMINAL.includes(job.state)) return;
    let cancelled = false;
    const timer = setTimeout(() => {
      void jobs
        .get(job.id)
        .then(record => {
          if (cancelled) return;
          setJob({ id: job.id, state: record.state, detail: detailOf(record) });
        })
        .catch((err: unknown) => {
          if (!cancelled) setJob({ id: job.id, state: 'unknown', detail: `Not loaded: ${codeOf(err)}` });
        });
    }, POLL_MS);
    return () => {
      cancelled = true;
      clearTimeout(timer);
    };
  }, [job, foreground]);

  return (
    <Screen title="Research">
      <VStack spacing={12}>
        <TextInput testId="topic" value={topic} placeholder="Topic" onChange={event => setTopic(String(event?.value ?? ''))} />
        <Button testId="submit" label="Research" disabled={topic.trim() === ''} onPress={() => { void submit(); }} />
        <Text testId="state" style={{ fontSize: 'headline' }}>
          {job === undefined ? 'Ready' : job.state}
        </Text>
        <Text testId="detail" lineLimit={4} style={{ fontSize: 'caption', color: 'textSecondary' }}>
          {job?.detail ?? ''}
        </Text>
      </VStack>
    </Screen>
  );
}

/**
 * Result line. The capability registry's `jobs.get` result carries `state` and
 * `error` but no result payload yet (see README), so the payload is read
 * tolerantly: a host that starts returning `result` shows up here without an
 * app change. Failures render their `error` text.
 */
function detailOf(record: object): string {
  const extra = record as Record<string, unknown>;
  const result = extra['result'];
  if (typeof result === 'string' && result !== '') return result;
  if (result !== undefined && typeof result === 'object' && result !== null) return JSON.stringify(result);
  const failure = extra['error'];
  if (typeof failure === 'string' && failure !== '') return `Failed: ${failure}`;
  return '';
}

/** Registry error codes surface as `…: CODE` (SDK-04). */
function codeOf(err: unknown): string {
  return typeof err === 'object' && err !== null && 'code' in err ? String((err as { code: unknown }).code) : 'INTERNAL';
}
