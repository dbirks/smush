import { useCallback, useState } from 'react';
import { api } from '../api/client';
import { Button, Card, Content, CopyField, ErrorBanner, Header } from '../components';
import { useLoad } from '../hooks/useLoad';

// PairingQR mirrors GET /admin/pairing/qr. The QR carries discovery data only: the HTTPS
// base URL plus the leaf certificate's SPKI digest. It never carries a token, phrase, private
// key or device credential (AC-22) — the phone still runs the normal phrase approval flow.
interface PairingQR {
  payload: string;
  svg: string;
  version?: number;
  mask?: number;
  publicUrl?: string;
  requiresTls: boolean;
  message?: string;
}

// QR_DISPLAY_SIZE is the on-screen size in CSS pixels; the symbol scales cleanly.
const QR_DISPLAY_SIZE = 240;

// svgDataUrl embeds the server-rendered symbol as an image, never as markup: the console
// renders no HTML of its own (see the "never uses raw HTML rendering" console test) and an
// <img> data URL cannot execute script.
function svgDataUrl(svg: string): string {
  const bytes = new TextEncoder().encode(svg);
  let binary = '';
  for (const byte of bytes) {
    binary += String.fromCharCode(byte);
  }
  return `data:image/svg+xml;base64,${btoa(binary)}`;
}

// HTTPS_REQUIRED is the fallback for a reply that reports TLS missing without a message.
const HTTPS_REQUIRED = 'Pairing requires HTTPS; configure TLS first';

export function PairDevice() {
  const [actionError, setActionError] = useState<unknown>();

  const loadQR = useCallback(() => api.get<PairingQR>('/admin/pairing/qr'), []);
  const qr = useLoad(loadQR);
  const reply = qr.data;

  return (
    <>
      <Header
        title="Pair a device"
        subtitle="Scan with the phone to learn where the server lives and which key to trust"
        actions={
          <>
            <Button onClick={() => void qr.reload()}>Refresh</Button>
            <a className="button secondary" href="#/devices">
              Back to devices
            </a>
          </>
        }
      />
      {!!actionError && <ErrorBanner error={actionError} />}

      <section className="section">
        <Content data={reply} error={qr.error} feature="Pairing QR">
          {reply?.requiresTls ? (
            <Card>
              <h2>No QR code</h2>
              <p role="status">{reply.message || HTTPS_REQUIRED}</p>
              <p className="muted">
                The pairing code pins the server key, so it is only shown over HTTPS. Set
                <code> tls_cert</code> and <code>tls_key</code> (and <code> public_url</code>) in
                <code> &lt;home&gt;/config/server.toml</code>, restart the server, then refresh this
                page.
              </p>
            </Card>
          ) : (
            <Card>
              <img
                className="pair-qr"
                src={svgDataUrl(reply?.svg ?? '')}
                alt="Pairing QR code"
                width={QR_DISPLAY_SIZE}
                height={QR_DISPLAY_SIZE}
              />
              <h2>Pairing address</h2>
              <CopyField value={reply?.payload ?? ''} />
              <p className="muted">
                Scanning tells the phone where to connect and what to trust; the device then shows a
                four-word phrase which you approve under <a href="#/devices">Devices</a>. The code
                itself carries no credentials, and it changes as soon as the certificate changes.
              </p>
              <Button
                onClick={() => {
                  void qr.reload().catch((e: unknown) => setActionError(e));
                }}
              >
                Reload code
              </Button>
            </Card>
          )}
        </Content>
      </section>
    </>
  );
}
