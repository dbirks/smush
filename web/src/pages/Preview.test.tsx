import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { Preview } from './Preview';

// The preview iframe host is a separate origin; the panel only needs the controller it hands back.
const { controller } = vi.hoisted(() => ({
  controller: {
    simulate: vi.fn(),
    reset: vi.fn(),
    load: vi.fn(),
    sendEvent: vi.fn(),
    sendDebug: vi.fn(async () => null),
    onTree: vi.fn(() => () => {}),
    onLog: vi.fn(() => () => {}),
    onFatal: vi.fn(() => () => {}),
    onReady: vi.fn(() => () => {}),
    dispose: vi.fn(),
  },
}));

vi.mock('../../../packages/preview/src/embed', () => ({
  buildPreviewUrl: (origin: string) => `${origin}/index.html#parent=http%3A%2F%2Flocalhost`,
  createPreview: () => controller,
  PreviewDebugError: class extends Error {},
}));

const SESSION = { profile: 'watch' };
const BUNDLE = { bundle: 'export default {}', manifest: { name: 'idea-inbox', grants: ['storage.db', 'voice.dictate', 'outbox'] } };
const INFO = { previewOrigin: 'http://127.0.0.1:8081' };

const json = (data: unknown, status = 200) =>
  new Response(JSON.stringify(data), { status, headers: { 'Content-Type': 'application/json' } });

/** Serves the page data and parks the long poll, so nothing re-enters the command loop. */
function mockServer() {
  const fetcher = vi.fn(async (url: RequestInfo | URL) => {
    const u = String(url);
    if (u.endsWith('/preview/sessions/sess-1')) return json(SESSION);
    if (u.endsWith('/preview/sessions/sess-1/bundle')) return json(BUNDLE);
    if (u.endsWith('/info')) return json(INFO);
    if (u.includes('/next')) return new Promise<Response>(() => {});
    return json({});
  });
  vi.stubGlobal('fetch', fetcher);
  return fetcher;
}

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  vi.unstubAllGlobals();
});

async function renderPanel() {
  mockServer();
  render(<Preview id="sess-1" />);
  const group = await screen.findByRole('group', { name: 'Simulate' });
  // The panel can paint before the effect that creates the preview controller has run (seen on a loaded CI
  // runner): wait for the controller, or an early click goes to a null controller and is dropped.
  await waitFor(() => expect(controller.onReady).toHaveBeenCalled());
  return group;
}

describe('Preview simulate panel (W-02)', () => {
  it('offers a transcript field, an offline switch and one row per manifest grant', async () => {
    await renderPanel();
    expect(screen.getByLabelText('Transcript')).toBeTruthy();
    expect(screen.getByLabelText('Offline')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Set' })).toBeTruthy();
    for (const grant of BUNDLE.manifest.grants) {
      expect(screen.getByLabelText(grant)).toBeTruthy();
    }
    // Preview grants start granted (fake providers, SEC-03).
    for (const grant of BUNDLE.manifest.grants) {
      expect((screen.getByLabelText(grant) as HTMLSelectElement).value).toBe('granted');
    }
  });

  it('sends a simulated transcript and clears it with an empty field', async () => {
    await renderPanel();
    const input = screen.getByLabelText('Transcript') as HTMLInputElement;
    fireEvent.change(input, { target: { value: 'Cache rendered tiles' } });
    fireEvent.click(screen.getByRole('button', { name: 'Set' }));
    expect(controller.simulate).toHaveBeenLastCalledWith({ dictationText: 'Cache rendered tiles' });

    fireEvent.change(input, { target: { value: '' } });
    fireEvent.click(screen.getByRole('button', { name: 'Set' }));
    expect(controller.simulate).toHaveBeenLastCalledWith({ dictationText: null });
  });

  it('toggles the offline simulation from the checkbox', async () => {
    await renderPanel();
    const offline = screen.getByLabelText('Offline') as HTMLInputElement;
    fireEvent.click(offline);
    expect(controller.simulate).toHaveBeenLastCalledWith({ offline: true });
    fireEvent.click(offline);
    expect(controller.simulate).toHaveBeenLastCalledWith({ offline: false });
  });

  it('denies one grant without wiping the other simulated permissions', async () => {
    await renderPanel();
    fireEvent.change(screen.getByLabelText('voice.dictate'), { target: { value: 'denied' } });
    expect(controller.simulate).toHaveBeenLastCalledWith({ permissions: { 'voice.dictate': 'denied' } });

    fireEvent.change(screen.getByLabelText('outbox'), { target: { value: 'denied' } });
    expect(controller.simulate).toHaveBeenLastCalledWith({
      permissions: { 'voice.dictate': 'denied', outbox: 'denied' },
    });

    fireEvent.change(screen.getByLabelText('voice.dictate'), { target: { value: 'granted' } });
    expect(controller.simulate).toHaveBeenLastCalledWith({
      permissions: { 'voice.dictate': 'granted', outbox: 'denied' },
    });
  });

  it('keeps the frame and the existing controls alongside the panel', async () => {
    await renderPanel();
    const frame = document.querySelector('iframe[title="App preview"]') as HTMLIFrameElement | null;
    expect(frame).toBeTruthy();
    expect(frame?.getAttribute('sandbox')).toBe('allow-scripts');
    expect(frame?.src).toContain('http://127.0.0.1:8081/index.html');
    expect(screen.getByRole('button', { name: 'Reset' })).toBeTruthy();
    expect(screen.getByLabelText('Device')).toBeTruthy();
  });
});
