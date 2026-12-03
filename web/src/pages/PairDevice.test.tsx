import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { PairDevice } from './PairDevice';

// Fake server-rendered symbol; the console injects whatever the server draws.
const QR_SVG =
  '<svg xmlns="http://www.w3.org/2000/svg" width="53" height="53" viewBox="0 0 53 53">' +
  '<rect x="0" y="0" width="53" height="53" fill="#ffffff"/>' +
  '<rect x="4" y="4" width="1" height="1" fill="#000000"/></svg>';

const PAYLOAD =
  'smush://pair?v=1&url=https%3A%2F%2Fsmush.example.net%3A8443&spki=OdXX4WOuh87rnc0F7bIVmpfATB3I5dDQ4HaoUhK1gRM';

const json = (data: unknown, status = 200) =>
  new Response(JSON.stringify(data), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });

const errResp = (status: number, code: string, message: string) =>
  json({ error: { code, message }, requestId: 'req-1' }, status);

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe('PairDevice', () => {
  it('renders the server SVG and the payload it encodes', async () => {
    const fetcher = vi.fn(async (_url: RequestInfo | URL) =>
      json({ payload: PAYLOAD, svg: QR_SVG, version: 7, mask: 2, publicUrl: 'https://smush.example.net:8443', requiresTls: false }),
    );
    vi.stubGlobal('fetch', fetcher);

    const { container } = render(<PairDevice />);
    expect(await screen.findByText(PAYLOAD)).toBeTruthy();
    expect(String(fetcher.mock.calls[0][0])).toBe('/api/v1/admin/pairing/qr');

    // The server-rendered symbol arrives as an image, never as injected markup.
    const img = screen.getByRole('img', { name: 'Pairing QR code' }) as HTMLImageElement;
    expect(img.tagName).toBe('IMG');
    expect(img.src.startsWith('data:image/svg+xml;base64,')).toBe(true);
    expect(atob(img.src.slice('data:image/svg+xml;base64,'.length))).toBe(QR_SVG);
    expect(container.innerHTML).not.toContain('<svg');
    expect(screen.queryByRole('status')).toBeNull();
  });

  it('shows the HTTPS-required message instead of a code', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json({ payload: '', svg: '', requiresTls: true, message: 'Pairing requires HTTPS; configure TLS first' })),
    );
    const { container } = render(<PairDevice />);

    expect(await screen.findByText('Pairing requires HTTPS; configure TLS first')).toBeTruthy();
    expect(screen.getByText('No QR code')).toBeTruthy();
    expect(screen.queryByRole('img', { name: 'Pairing QR code' })).toBeNull();
    expect(container.querySelector('img.pair-qr')).toBeNull();
  });

  it('falls back to the HTTPS message when the reply omits it', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => json({ payload: '', svg: '', requiresTls: true })));
    render(<PairDevice />);
    expect(await screen.findByText(/Pairing requires HTTPS; configure TLS first/)).toBeTruthy();
  });

  it('reloads the code on demand', async () => {
    const fetcher = vi.fn(async (_url: RequestInfo | URL) => json({ payload: PAYLOAD, svg: QR_SVG, requiresTls: false }));
    vi.stubGlobal('fetch', fetcher);
    render(<PairDevice />);
    await screen.findByText(PAYLOAD);
    expect(fetcher).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
    await waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
  });

  it('reports API failures and the not-available state', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => errResp(500, 'INTERNAL', 'qr boom')));
    render(<PairDevice />);
    expect(await screen.findByText('qr boom')).toBeTruthy();

    cleanup();
    vi.stubGlobal('fetch', vi.fn(async () => errResp(404, 'NOT_FOUND', 'no pairing qr')));
    render(<PairDevice />);
    expect(await screen.findByText(/not available yet/i)).toBeTruthy();
  });

  it('never renders a credential-looking value of its own', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        json({
          payload: PAYLOAD,
          svg: QR_SVG,
          requiresTls: false,
          // A stray secret field must not be displayed even if a server adds one.
          token: 'super-secret-token',
          phrase: 'alpha bravo charlie delta',
        }),
      ),
    );
    render(<PairDevice />);
    await screen.findByText(PAYLOAD);
    expect(document.body.textContent).not.toContain('super-secret-token');
    expect(document.body.textContent).not.toContain('alpha bravo charlie delta');
  });
});
