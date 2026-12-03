import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
} from 'react';
import { api, isNotImplementedError, unwrapItems } from '../api/client';
import type { AppRecord, Generation, Page } from '../api/types';
import { Button, EmptyState, ErrorBanner, Header, NotAvailableState, Spinner } from '../components';
import { useLoad } from '../hooks/useLoad';
import '../editor.css';

/** Prefix of the localStorage keys holding browser-local drafts (AC-31). */
export const DRAFT_PREFIX = 'smush.editor.draft.v1';

/** Banner shown on the editor page; the wording is part of the acceptance text. */
export const DRAFT_BANNER =
  'Edits are local drafts. Nothing is saved to the server or run until you rebuild and deploy from your project with `smush deploy`.';

const TAB_TEXT = '  ';

export function draftKey(appId: string, generation: number, path: string): string {
  return `${DRAFT_PREFIX}.${appId}.${generation}.${path}`;
}

export function patchFileName(appId: string, generation: number): string {
  const safe = appId.replace(/[^A-Za-z0-9._-]/g, '_');
  return `smush-drafts-${safe}-v${generation}.patch`;
}

interface DraftRecord {
  v: 1;
  text: string;
  updatedAt: string;
}

function storage(): Storage | undefined {
  try {
    return typeof localStorage === 'undefined' ? undefined : localStorage;
  } catch {
    return undefined;
  }
}

export function readDraft(appId: string, generation: number, path: string): string | undefined {
  const raw = storage()?.getItem(draftKey(appId, generation, path));
  if (raw === null || raw === undefined) return undefined;
  try {
    const parsed = JSON.parse(raw) as DraftRecord;
    return typeof parsed.text === 'string' ? parsed.text : undefined;
  } catch {
    return undefined;
  }
}

function writeDraft(appId: string, generation: number, path: string, text: string): void {
  const store = storage();
  if (!store) return;
  const record: DraftRecord = { v: 1, text, updatedAt: new Date().toISOString() };
  try {
    store.setItem(draftKey(appId, generation, path), JSON.stringify(record));
  } catch {
    /* quota or private mode: the edit stays in memory for this session */
  }
}

export function clearDraft(appId: string, generation: number, path: string): void {
  try {
    storage()?.removeItem(draftKey(appId, generation, path));
  } catch {
    /* ignore */
  }
}

export interface PatchFile {
  path: string;
  /** Server content of the file when it was loaded, undefined when never visited. */
  original?: string;
  draft: string;
}

function splitLines(text: string | undefined): string[] {
  if (!text) return [];
  return text.split('\n');
}

/**
 * buildPatch renders the local drafts as one plain-text, patch-style document. The
 * output is deterministic (sorted paths, no timestamps) so it can be diffed by hand
 * and asserted in tests. It is never sent anywhere: the caller hands it to a Blob.
 */
export function buildPatch(appId: string, generation: number, files: PatchFile[]): string {
  const ordered = [...files].sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
  const parts: string[] = [
    '# smush local source drafts',
    `# app: ${appId}`,
    `# generation: ${generation}`,
    '# Nothing was sent to the server. Copy these files into your project, then run `smush deploy`.',
    '',
  ];
  for (const file of ordered) {
    const before = splitLines(file.original);
    const after = splitLines(file.draft);
    parts.push(
      `--- a/${file.path}`,
      `+++ b/${file.path}`,
      `@@ -${before.length ? 1 : 0},${before.length} +${after.length ? 1 : 0},${after.length} @@`,
    );
    for (const line of before) parts.push(`-${line}`);
    for (const line of after) parts.push(`+${line}`);
    parts.push('');
  }
  return parts.join('\n');
}

function normalizeFiles(value: string[] | { files?: string[]; items?: string[] } | null): string[] {
  if (Array.isArray(value)) return value;
  if (Array.isArray(value?.files)) return value.files;
  if (Array.isArray(value?.items)) return value.items;
  return [];
}

function latestGeneration(generations: Generation[], app?: AppRecord): number {
  let max = 0;
  for (const g of generations) {
    if (typeof g.generation === 'number' && g.generation > max) max = g.generation;
  }
  if (max > 0) return max;
  const fromApp = Number(app?.latestGeneration ?? 0);
  return Number.isFinite(fromApp) && fromApp > 0 ? fromApp : 0;
}

export function SourceEditor({ id }: { id: string }) {
  const loadApp = useCallback(async (): Promise<AppRecord> => {
    try {
      return await api.get<AppRecord>(`/apps/${encodeURIComponent(id)}`);
    } catch (err) {
      if (isNotImplementedError(err)) {
        const list = unwrapItems(await api.get<Page<AppRecord> | AppRecord[]>('/apps'));
        const found = list.find((a) => a.id === id || a.slug === id || a.appId === id);
        if (found) return found;
      }
      throw err;
    }
  }, [id]);
  const appState = useLoad(loadApp);
  const app = appState.data;
  const appId = app?.id ?? id;

  const loadGenerations = useCallback(
    () =>
      api
        .get<Page<Generation> | Generation[]>(`/apps/${encodeURIComponent(appId)}/generations`)
        .then(unwrapItems),
    [appId],
  );
  const gensState = useLoad(loadGenerations);
  const generation = useMemo(
    () => latestGeneration(gensState.data ?? [], app),
    [gensState.data, app],
  );

  const [files, setFiles] = useState<string[]>();
  const [listError, setListError] = useState<unknown>();
  const [selected, setSelected] = useState('');
  const [manualPath, setManualPath] = useState('');
  const [original, setOriginal] = useState<string>();
  const [text, setText] = useState('');
  const [fileError, setFileError] = useState<unknown>();
  const [loadingFile, setLoadingFile] = useState(false);
  const [dirty, setDirty] = useState<Record<string, boolean>>({});
  const [downloadError, setDownloadError] = useState<string>();

  const originals = useRef(new Map<string, string>());
  const gutter = useRef<HTMLDivElement>(null);
  const editor = useRef<HTMLTextAreaElement>(null);

  const ready = generation > 0;

  useEffect(() => {
    originals.current.clear();
    setFiles(undefined);
    setListError(undefined);
    setSelected('');
    setOriginal(undefined);
    setText('');
    setDirty({});
    setFileError(undefined);
  }, [appId, generation]);

  useEffect(() => {
    if (!ready) return;
    let cancelled = false;
    void api
      .get<string[] | { files?: string[]; items?: string[] }>(
        `/apps/${encodeURIComponent(appId)}/generations/${generation}/files`,
      )
      .then((res) => {
        if (cancelled) return;
        const next = normalizeFiles(res);
        setFiles(next);
        if (next.length > 0) setSelected((cur) => (cur ? cur : next[0]));
      })
      .catch((err) => {
        if (!cancelled) setListError(err);
      });
    return () => {
      cancelled = true;
    };
  }, [appId, generation, ready]);

  function showFile(path: string, body: string) {
    const draft = readDraft(appId, generation, path);
    setOriginal(body);
    setText(draft ?? body);
    setDirty((prev) => ({ ...prev, [path]: draft !== undefined && draft !== body }));
  }

  useEffect(() => {
    if (!ready || !selected) return;
    const cached = originals.current.get(selected);
    if (cached !== undefined) {
      showFile(selected, cached);
      return;
    }
    let cancelled = false;
    setLoadingFile(true);
    setFileError(undefined);
    void api
      .getText(
        `/apps/${encodeURIComponent(appId)}/generations/${generation}/files?path=${encodeURIComponent(selected)}`,
      )
      .then((body) => {
        if (cancelled) return;
        originals.current.set(selected, body);
        showFile(selected, body);
      })
      .catch((err) => {
        if (!cancelled) setFileError(err);
      })
      .finally(() => {
        if (!cancelled) setLoadingFile(false);
      });
    return () => {
      cancelled = true;
    };
  }, [appId, generation, selected, ready]);

  const dirtyPaths = useMemo(() => Object.keys(dirty).filter((p) => dirty[p]), [dirty]);

  function changeText(next: string) {
    const path = selected;
    if (!path) return;
    setText(next);
    if (original !== undefined && next === original) {
      clearDraft(appId, generation, path);
      setDirty((prev) => ({ ...prev, [path]: false }));
      return;
    }
    writeDraft(appId, generation, path, next);
    setDirty((prev) => (prev[path] ? prev : { ...prev, [path]: true }));
  }

  function handleKeyDown(e: KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key !== 'Tab' || e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return;
    e.preventDefault();
    const el = e.currentTarget;
    const start = el.selectionStart ?? el.value.length;
    const end = el.selectionEnd ?? start;
    changeText(el.value.slice(0, start) + TAB_TEXT + el.value.slice(end));
    const caret = start + TAB_TEXT.length;
    requestAnimationFrame(() => {
      if (!editor.current) return;
      editor.current.selectionStart = caret;
      editor.current.selectionEnd = caret;
    });
  }

  function discardDraft() {
    if (!selected) return;
    clearDraft(appId, generation, selected);
    setDirty((prev) => ({ ...prev, [selected]: false }));
    setText(original ?? '');
  }

  function collectPatch(): PatchFile[] {
    return dirtyPaths.map((path) => ({
      path,
      original: originals.current.get(path),
      draft: path === selected ? text : (readDraft(appId, generation, path) ?? ''),
    }));
  }

  function downloadChanges() {
    setDownloadError(undefined);
    const entries = collectPatch();
    if (entries.length === 0) return;
    const body = buildPatch(appId, generation, entries);
    if (typeof URL.createObjectURL !== 'function') {
      setDownloadError('This browser cannot download the draft file.');
      return;
    }
    const url = URL.createObjectURL(new Blob([body], { type: 'text/plain;charset=utf-8' }));
    const anchor = document.createElement('a');
    anchor.href = url;
    anchor.download = patchFileName(appId, generation);
    document.body.appendChild(anchor);
    anchor.click();
    anchor.remove();
    URL.revokeObjectURL(url);
  }

  const banner = (
    <p className="editor-banner" role="note">
      {DRAFT_BANNER}
    </p>
  );

  if (appState.error) {
    return (
      <>
        <Header title="Edit source" subtitle={id} />
        {banner}
        {isNotImplementedError(appState.error) ? (
          <NotAvailableState feature="App record" />
        ) : (
          <ErrorBanner error={appState.error} />
        )}
      </>
    );
  }

  if (!app || gensState.error || appState.data === undefined) {
    return (
      <>
        <Header title="Edit source" subtitle={id} />
        {banner}
        {gensState.error ? (
          isNotImplementedError(gensState.error) ? (
            <NotAvailableState feature="Generations" />
          ) : (
            <ErrorBanner error={gensState.error} />
          )
        ) : (
          <Spinner />
        )}
      </>
    );
  }

  if (gensState.data === undefined || !ready) {
    return (
      <>
        <Header
          title={`Edit source — ${app.name}`}
          subtitle={app.appId ?? app.id}
          actions={
            <a className="button" href={`#/apps/${encodeURIComponent(id)}`}>
              ← Back to app
            </a>
          }
        />
        {banner}
        {gensState.data === undefined ? (
          <Spinner />
        ) : (
          <EmptyState
            title="No source to edit"
            detail="This app has no built generation yet. Build one with `smush build` and deploy it before editing."
          />
        )}
      </>
    );
  }

  const lineCount = Math.max(1, splitLines(text).length);
  const lineNumbers = Array.from({ length: lineCount }, (_, i) => String(i + 1)).join('\n');
  const dirtyCount = dirtyPaths.length;

  return (
    <>
      <Header
        title={`Edit source — ${app.name}`}
        subtitle={`${app.appId ?? app.id} · generation v${generation} · latest build`}
        actions={
          <a className="button" href={`#/apps/${encodeURIComponent(id)}`}>
            ← Back to app
          </a>
        }
      />
      {banner}

      <div className="editor-layout">
        <div className="editor-files">
          {listError ? (
            isNotImplementedError(listError) ? (
              <NotAvailableState feature="Source file listing" />
            ) : (
              <p className="muted">File listing unavailable; load a file by path below.</p>
            )
          ) : files === undefined ? (
            <Spinner />
          ) : files.length === 0 ? (
            <EmptyState title="Empty source archive" detail="No source files in this generation." />
          ) : (
            <div role="list" aria-label="Source files">
              {files.map((path) => (
                <button
                  key={path}
                  type="button"
                  className={selected === path ? 'selected' : undefined}
                  onClick={() => setSelected(path)}
                >
                  {path}
                  {dirty[path] && <span className="editor-dirty"> modified</span>}
                </button>
              ))}
            </div>
          )}
          <form
            className="editor-path-form"
            onSubmit={(e) => {
              e.preventDefault();
              const path = manualPath.trim();
              if (path) setSelected(path);
            }}
          >
            <label>
              <span>Open path</span>
              <input
                value={manualPath}
                placeholder="src/index.tsx"
                onChange={(e) => setManualPath(e.target.value)}
              />
            </label>
            <Button type="submit">Open</Button>
          </form>
        </div>

        <div className="editor-pane">
          <div className="editor-toolbar">
            <span className="mono">{selected || 'no file selected'}</span>
            <span
              className="editor-status"
              role="status"
            >{`${dirtyCount} ${dirtyCount === 1 ? 'file' : 'files'} modified locally`}</span>
            <Button onClick={discardDraft} disabled={!selected || !dirty[selected]}>
              Discard draft
            </Button>
            <Button variant="primary" onClick={downloadChanges} disabled={dirtyCount === 0}>
              Download changes
            </Button>
          </div>
          {!!downloadError && <p className="editor-error">{downloadError}</p>}
          {!!fileError && <ErrorBanner error={fileError} />}
          {loadingFile ? (
            <Spinner />
          ) : original === undefined ? (
            <EmptyState title="No file selected" detail="Pick a file, or open one by path." />
          ) : (
            <div className="editor-frame">
              <div className="editor-gutter" aria-hidden="true" ref={gutter}>
                {lineNumbers}
              </div>
              <textarea
                className="editor-textarea"
                aria-label={`Source editor for ${selected}`}
                ref={editor}
                spellCheck={false}
                value={text}
                onChange={(e) => changeText(e.target.value)}
                onKeyDown={handleKeyDown}
                onScroll={(e) => {
                  if (gutter.current) gutter.current.scrollTop = e.currentTarget.scrollTop;
                }}
              />
            </div>
          )}
        </div>
      </div>
    </>
  );
}
