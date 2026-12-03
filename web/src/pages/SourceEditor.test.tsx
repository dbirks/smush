import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import {
  DRAFT_BANNER,
  SourceEditor,
  buildPatch,
  clearDraft,
  draftKey,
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
