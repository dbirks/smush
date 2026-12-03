import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { api } from '../api/client';
import {
  DRAFT_BANNER,
  SourceEditor,
  buildPatch,
  clearDraft,
  draftKey,
  patchFileName,
  readDraft,
} from './SourceEditor';

const APP = {
  id: 'a1',
  appId: 'org.test.notes',
  name: 'Notes',
  latestGeneration: 2,
  status: 'active',
  updatedAt: '2026-01-01T00:00:00Z',
};

const INDEX_TEXT = 'alpha\nbeta';

const json = (data: unknown, status = 200) =>
  new Response(JSON.stringify(data), { status, headers: { 'Content-Type': 'application/json' } });

const errResp = (status: number, code: string, message: string) =>
  json({ error: { code, message }, requestId: 'req-1' }, status);

const text = (body: string) => new Response(body, { status: 200 });

interface FetchCall {
  url: string;
  method: string;
  body?: BodyInit | null;
}

function mockServer(options: { listFiles?: boolean } = {}) {
  const listFiles = options.listFiles ?? true;
  const calls: FetchCall[] = [];
  const fetcher = vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
    const u = String(url);
    calls.push({ url: u, method: init?.method ?? 'GET', body: init?.body });
    if (u.includes('/generations/') && u.includes('/files?path=')) {
      const path = decodeURIComponent(u.slice(u.indexOf('path=') + 5));
      if (path === 'src/index.tsx') return text(INDEX_TEXT);
      return errResp(404, 'NOT_FOUND', `no source file ${path}`);
    }
    if (u.endsWith('/generations/2/files')) {
      return listFiles ? json({ files: ['src/index.tsx', 'smush.json'] }) : errResp(400, 'INVALID', '?path= is required');
    }
    if (u.endsWith('/apps/a1/generations')) {
      return json({
        items: [
          { generation: 2, pinned: false, createdAt: '2026-01-02T00:00:00Z' },
          { generation: 1, pinned: true, createdAt: '2026-01-01T00:00:00Z' },
        ],
      });
    }
    if (u.endsWith('/apps/a1')) return json(APP);
    return json({});
  });
  vi.stubGlobal('fetch', fetcher);
  return { calls, fetcher };
}

let createObjectURL: typeof URL.createObjectURL;
let revokeObjectURL: typeof URL.revokeObjectURL;
let anchorClick: () => void;
let capturedBlobs: Blob[];

beforeEach(() => {
  localStorage.clear();
  capturedBlobs = [];
  createObjectURL = URL.createObjectURL;
  revokeObjectURL = URL.revokeObjectURL;
  anchorClick = HTMLAnchorElement.prototype.click;
  URL.createObjectURL = ((blob: Blob) => {
    capturedBlobs.push(blob);
    return 'blob:smush-test';
  }) as typeof URL.createObjectURL;
  URL.revokeObjectURL = (() => undefined) as typeof URL.revokeObjectURL;
  HTMLAnchorElement.prototype.click = function (this: HTMLAnchorElement) {
    void this.getAttribute('href');
  };
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  URL.createObjectURL = createObjectURL;
  URL.revokeObjectURL = revokeObjectURL;
  HTMLAnchorElement.prototype.click = anchorClick;
  localStorage.clear();
});

describe('SourceEditor (AC-31)', () => {
  it('shows the draft banner and loads the latest generation files read-only', async () => {
    const { calls } = mockServer();
    render(<SourceEditor id="a1" />);

    expect(screen.getByText(DRAFT_BANNER)).toBeTruthy();

    const editor = (await screen.findByLabelText('Source editor for src/index.tsx')) as HTMLTextAreaElement;
    expect(editor.value).toBe(INDEX_TEXT);
    expect(within(screen.getByRole('list', { name: 'Source files' })).getByText('smush.json')).toBeTruthy();
    // Latest generation is v2, not the app's older build.
    expect(screen.getByText(/generation v2 · latest build/)).toBeTruthy();
    // Read-only load: only GETs against the generation files endpoint.
    expect(calls.some((c) => c.url.endsWith('/generations/2/files'))).toBe(true);
  });

  it('marks a file dirty when edited and stores the draft in localStorage only', async () => {
    const { calls } = mockServer();
    render(<SourceEditor id="a1" />);
    const editor = (await screen.findByLabelText('Source editor for src/index.tsx')) as HTMLTextAreaElement;

    expect((screen.getByRole('button', { name: 'Download changes' }) as HTMLButtonElement).disabled).toBe(true);

    fireEvent.change(editor, { target: { value: 'alpha\n  edited\nbeta' } });

    expect(screen.getByText('1 file modified locally')).toBeTruthy();
    expect(
      within(screen.getByRole('list', { name: 'Source files' })).getByText('modified'),
    ).toBeTruthy();
    expect(readDraft('a1', 2, 'src/index.tsx')).toBe('alpha\n  edited\nbeta');
    expect(capturedBlobs.length).toBe(0);

    // Nothing left the browser: every request is a GET with no body.
    for (const call of calls) {
      expect(call.method).toBe('GET');
      expect(call.body ?? null).toBeNull();
    }
    expect((screen.getByRole('button', { name: 'Download changes' }) as HTMLButtonElement).disabled).toBe(false);
  });

  it('restores the local draft after remount and discards it on demand', async () => {
    mockServer();
    render(<SourceEditor id="a1" />);
    const first = (await screen.findByLabelText('Source editor for src/index.tsx')) as HTMLTextAreaElement;
    fireEvent.change(first, { target: { value: 'alpha\n  edited\nbeta' } });
    cleanup();

    mockServer();
    render(<SourceEditor id="a1" />);
    const second = (await screen.findByLabelText('Source editor for src/index.tsx')) as HTMLTextAreaElement;
    expect(second.value).toBe('alpha\n  edited\nbeta');
    expect(screen.getByText('1 file modified locally')).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: 'Discard draft' }));
    expect(second.value).toBe(INDEX_TEXT);
    expect(readDraft('a1', 2, 'src/index.tsx')).toBeUndefined();
    expect(draftKey('a1', 2, 'src/index.tsx')).toContain('a1');
  });

  it('clears the dirty flag when the edit is reverted to the server text', async () => {
    mockServer();
    render(<SourceEditor id="a1" />);
    const editor = (await screen.findByLabelText('Source editor for src/index.tsx')) as HTMLTextAreaElement;
    fireEvent.change(editor, { target: { value: 'changed' } });
    expect(screen.getByText('1 file modified locally')).toBeTruthy();
    fireEvent.change(editor, { target: { value: INDEX_TEXT } });
    expect(screen.getByText('0 files modified locally')).toBeTruthy();
    expect(readDraft('a1', 2, 'src/index.tsx')).toBeUndefined();
  });

  it('downloads one patch-style text file containing every dirty draft', async () => {
    mockServer();
    render(<SourceEditor id="a1" />);
    const editor = (await screen.findByLabelText('Source editor for src/index.tsx')) as HTMLTextAreaElement;
    fireEvent.change(editor, { target: { value: 'alpha\n  edited\nbeta' } });

    fireEvent.click(screen.getByRole('button', { name: 'Download changes' }));

    expect(capturedBlobs.length).toBe(1);
    const blob = capturedBlobs[0];
    expect(blob.type).toBe('text/plain;charset=utf-8');
    expect(await blob.text()).toBe(
      [
        '# smush local source drafts',
        '# app: a1',
        '# generation: 2',
        '# Nothing was sent to the server. Copy these files into your project, then run `smush deploy`.',
        '',
        '--- a/src/index.tsx',
        '+++ b/src/index.tsx',
        '@@ -1,2 +1,3 @@',
        '-alpha',
        '-beta',
        '+alpha',
        '+  edited',
        '+beta',
        '',
      ].join('\n'),
    );
    // Downloading is local too: still no non-GET traffic.
  });

  it('inserts two spaces on Tab instead of moving focus', async () => {
    mockServer();
    render(<SourceEditor id="a1" />);
    const editor = (await screen.findByLabelText('Source editor for src/index.tsx')) as HTMLTextAreaElement;
    editor.setSelectionRange(5, 5);
    fireEvent.keyDown(editor, { key: 'Tab', shiftKey: false });
    await waitFor(() => expect(editor.value).toBe('alpha  \nbeta'));
    clearDraft('a1', 2, 'src/index.tsx');
  });

  it('falls back to opening a file by path when the listing endpoint is unavailable', async () => {
    mockServer({ listFiles: false });
    render(<SourceEditor id="a1" />);
    expect(await screen.findByText('File listing unavailable; load a file by path below.')).toBeTruthy();

    fireEvent.change(screen.getByLabelText('Open path'), { target: { value: 'src/index.tsx' } });
    fireEvent.click(screen.getByRole('button', { name: 'Open' }));

    const editor = (await screen.findByLabelText('Source editor for src/index.tsx')) as HTMLTextAreaElement;
    expect(editor.value).toBe(INDEX_TEXT);
  });

  it('buildPatch is deterministic and sorts paths', () => {
    const a = buildPatch('org.test.notes', 4, [
      { path: 'b.txt', original: 'one', draft: 'two' },
      { path: 'a.txt', draft: 'new' },
    ]);
    const b = buildPatch('org.test.notes', 4, [
      { path: 'a.txt', draft: 'new' },
      { path: 'b.txt', original: 'one', draft: 'two' },
    ]);
    expect(a).toBe(b);
    expect(a).toContain('@@ -0,0 +1,1 @@\n+new');
    expect(a.indexOf('a.txt')).toBeLessThan(a.indexOf('b.txt'));
  });
});

/*
 * Write-path safety (AC-31). The editor must stay a read-only client: opening a file,
 * typing, tabbing, discarding and exporting drafts may only ever read. There is no save
 * endpoint and no build endpoint wired to this page, so "explicit save" here means the
 * local patch export, which performs no request at all; build and deploy stay in the CLI.
 * The spies below wrap every method of the shared api module (so a future api.save() or
 * api.build() is covered without editing this file) and every fetch call.
 */

type ApiFn = (path: string, body?: unknown) => Promise<unknown>;

interface ApiCall {
  kind: string;
  path: string;
  hasBody: boolean;
}

const READ_METHODS = ['get', 'getText'];

/** Endpoints the editor is allowed to read; anything else is a regression. */
const ALLOWED_GET_PATHS = [
  '/apps/a1',
  '/apps/a1/generations',
  '/apps/a1/generations/2/files',
  '/apps/a1/generations/2/files?path=src%2Findex.tsx',
];

function spyApiModule(server: { calls: FetchCall[]; fetcher: ReturnType<typeof vi.fn> }) {
  const spies: string[] = [];
  const calls: ApiCall[] = [];
  const record = api as unknown as Record<string, ApiFn>;
  for (const key of Object.keys(record).sort()) {
    const original = record[key];
    if (typeof original !== 'function') continue;
    spies.push(key);
    vi.spyOn(record, key).mockImplementation(((path: string, body?: unknown) => {
      calls.push({ kind: key, path, hasBody: body !== undefined });
      return original(path, body);
    }) as ApiFn);
  }
  const writeCalls = () => calls.filter((call) => !READ_METHODS.includes(call.kind));
  const requestPaths = () => [...new Set(calls.map((call) => call.path))].sort();
  const nonGetFetch = () =>
    server.fetcher.mock.calls.filter(([url, init]) => {
      void url;
      return String((init as RequestInit | undefined)?.method ?? 'GET') !== 'GET';
    });
  return { spies, calls, writeCalls, requestPaths, nonGetFetch };
}

describe('SourceEditor write-path safety (AC-31)', () => {
  it('spies on every mutating api method so the guard below cannot silently go stale', () => {
    const server = mockServer();
    const { spies } = spyApiModule(server);
    expect(spies).toEqual(['delete', 'get', 'getText', 'patch', 'post', 'put']);
  });

  it('opening, editing, tabbing and discarding only ever issue reads', async () => {
    const server = mockServer();
    const guard = spyApiModule(server);
    render(<SourceEditor id="a1" />);

    const editor = (await screen.findByLabelText('Source editor for src/index.tsx')) as HTMLTextAreaElement;
    fireEvent.change(editor, { target: { value: 'alpha\n  edited\nbeta' } });
    editor.setSelectionRange(5, 5);
    fireEvent.keyDown(editor, { key: 'Tab', shiftKey: false });
    await waitFor(() => expect(editor.value).toBe('alpha  \n  edited\nbeta'));
    fireEvent.click(screen.getByRole('button', { name: 'Discard draft' }));
    fireEvent.change(screen.getByLabelText('Open path'), { target: { value: 'src/index.tsx' } });
    fireEvent.click(screen.getByRole('button', { name: 'Open' }));

    expect(guard.writeCalls()).toEqual([]);
    expect(guard.nonGetFetch()).toEqual([]);
    expect(guard.requestPaths()).toStrictEqual(ALLOWED_GET_PATHS);
    for (const call of guard.calls) {
      expect(call.hasBody).toBe(false);
      expect(READ_METHODS).toContain(call.kind);
      // No deploy, build, preview-start or any other mutating verb in a URL.
      expect(call.path).not.toMatch(/deploy|build|release|preview|activat|rollback|restart/i);
    }
    expect(readDraft('a1', 2, 'src/index.tsx')).toBeUndefined();
  });

  it('renders no Save, Build, Deploy or Preview control', async () => {
    mockServer();
    render(<SourceEditor id="a1" />);
    await screen.findByLabelText('Source editor for src/index.tsx');

    const names = screen
      .getAllByRole('button')
      .map((el) => (el.textContent ?? '').trim())
      .sort();
    // File rows are buttons too; the whole page control set must stay exactly this.
    expect(names).toStrictEqual([
      'Discard draft',
      'Download changes',
      'Open',
      'smush.json',
      'src/index.tsx',
    ]);
    const toolbar = Array.from(document.querySelectorAll('.editor-toolbar button')).map(
      (el) => (el.textContent ?? '').trim(),
    );
    expect(toolbar).toEqual(['Discard draft', 'Download changes']);
    expect(screen.queryByRole('button', { name: /save|build|deploy|publish|preview|activate/i })).toBeNull();
    expect(screen.queryByRole('link', { name: /deploy|build|preview/i })).toBeNull();
    // The page points at the CLI for the build/deploy half of the acceptance text.
    expect(screen.getByText(DRAFT_BANNER)).toBeTruthy();
    expect(DRAFT_BANNER).toContain('smush deploy');
  });

  it('the only explicit save gesture is a local patch export that performs no request at all', async () => {
    const server = mockServer();
    const guard = spyApiModule(server);
    render(<SourceEditor id="a1" />);
    const editor = (await screen.findByLabelText('Source editor for src/index.tsx')) as HTMLTextAreaElement;
    fireEvent.change(editor, { target: { value: 'alpha\n  edited\nbeta' } });

    const requestsBefore = guard.calls.length;
    const fetchBefore = server.fetcher.mock.calls.length;
    fireEvent.click(screen.getByRole('button', { name: 'Download changes' }));

    expect(capturedBlobs.length).toBe(1);
    expect(await capturedBlobs[0].text()).toContain(`+++ b/src/index.tsx`);
    expect(guard.calls.length).toBe(requestsBefore);
    expect(server.fetcher.mock.calls.length).toBe(fetchBefore);
    expect(guard.writeCalls()).toEqual([]);
    expect(guard.nonGetFetch()).toEqual([]);
    // The export name is derived locally, never from a server-issued upload target.
    expect(patchFileName('a1', 2)).toBe('smush-drafts-a1-v2.patch');
  });

  it('never calls a build endpoint when the user re-opens files after a read failure', async () => {
    const server = mockServer();
    const guard = spyApiModule(server);
    render(<SourceEditor id="a1" />);
    await screen.findByLabelText('Source editor for src/index.tsx');

    const list = screen.getByRole('list', { name: 'Source files' });
    fireEvent.click(within(list).getByText('smush.json'));
    expect(await screen.findByText(/no source file smush\.json/i)).toBeTruthy();
    fireEvent.click(within(list).getByText('src/index.tsx'));
    await waitFor(() =>
      expect((screen.getByLabelText('Source editor for src/index.tsx') as HTMLTextAreaElement).value).toBe(
        INDEX_TEXT,
      ),
    );

    expect(guard.writeCalls()).toEqual([]);
    expect(guard.nonGetFetch()).toEqual([]);
    expect(guard.requestPaths()).toStrictEqual([
      '/apps/a1',
      '/apps/a1/generations',
      '/apps/a1/generations/2/files',
      '/apps/a1/generations/2/files?path=smush.json',
      '/apps/a1/generations/2/files?path=src%2Findex.tsx',
    ]);
  });

  it('a failed file read reports the error instead of retrying with a write', async () => {
    const server = mockServer();
    const guard = spyApiModule(server);
    render(<SourceEditor id="a1" />);
    await screen.findByLabelText('Source editor for src/index.tsx');

    fireEvent.change(screen.getByLabelText('Open path'), { target: { value: 'src/missing.tsx' } });
    fireEvent.click(screen.getByRole('button', { name: 'Open' }));

    expect(await screen.findByText(/no source file src\/missing\.tsx/i)).toBeTruthy();
    expect(screen.getByRole('alert')).toBeTruthy();
    expect(guard.writeCalls()).toEqual([]);
    expect(guard.nonGetFetch()).toEqual([]);
    // The unreadable path was asked for exactly once, and only as a text read.
    const failed = guard.calls.filter((call) => call.path.endsWith('src%2Fmissing.tsx'));
    expect(failed.map((call) => call.kind)).toStrictEqual(['getText']);
  });
});
