import { useEffect, useRef, useState } from 'react';
import { api, ApiError } from '../api/client';
import { buildPreviewUrl, createPreview, type DebugCommand, type PreviewController, type PreviewManifest, type PreviewProfile, type SimSettings } from '../../../packages/preview/src/embed';

type Command = { id: string; command: string; args?: Record<string, unknown> };
type Bundle = { bundle: string; manifest: PreviewManifest & { requestedCapabilities?: string[] } };
// W-02 preview profiles (approximate CSS px, not a simulator).
const SIZES: Record<PreviewProfile, { width: number; height: number }> = { watch: { width: 184, height: 224 }, iphone: { width: 390, height: 844 }, android: { width: 412, height: 915 } };
// Preview runs against fake providers (SEC-03), so the signed requested capabilities start granted;
// the simulate controls can still deny them.
const withPreviewGrants = (b: Bundle): Bundle => ({ ...b, manifest: { ...b.manifest, grants: b.manifest.grants ?? b.manifest.requestedCapabilities ?? [] } });

export function Preview({ id }: { id: string }) {
  const frame = useRef<HTMLIFrameElement>(null);
  const controller = useRef<PreviewController | null>(null);
  const ready = useRef(false);
  const [profile, setProfile] = useState<PreviewProfile>('watch');
  const profileRef = useRef(profile);
  profileRef.current = profile;
  const [origin, setOrigin] = useState('');
  const [data, setData] = useState<Bundle>();
  const [logs, setLogs] = useState<string[]>([]);
  const [error, setError] = useState('');
  const base = `/preview/sessions/${encodeURIComponent(id)}`;
  useEffect(() => {
    let stopped = false;
    void Promise.all([api.get<{profile: PreviewProfile}>(base), api.get<Bundle>(`${base}/bundle`), api.get<{previewOrigin:string}>('/info')]).then(([session, bundle, info]) => {
      if (!stopped) { setProfile(session.profile); setData(withPreviewGrants(bundle)); setOrigin(info.previewOrigin); }
    }).catch(e => { if (!stopped) setError(String(e)); });
    return () => { stopped = true; };
  }, [base]);
  useEffect(() => {
    if (!frame.current || !origin || !data) return;
    let stopped = false;
    const c = createPreview(frame.current, origin); controller.current = c;
    c.onLog(entry => setLogs(lines => [...lines, `${entry.level}: ${entry.message}`].slice(-200)));
    c.onFatal(message => setLogs(lines => [...lines, `fatal: ${message}`].slice(-200)));
    c.onReady(() => { ready.current = true; c.load({ ...data, profile: profileRef.current }); });
    const poll = async () => {
      while (!stopped) {
        try {
          const cmd = await api.get<Command | undefined>(`${base}/next?wait=25`);
          if (stopped) break;
          if (!cmd) continue;
          try {
            let result: unknown = null;
            if (cmd.command === 'reset') c.reset();
            else if (cmd.command === 'simulate') c.simulate((cmd.args ?? {}) as SimSettings);
            else result = await c.sendDebug(cmd.command as DebugCommand, cmd.args);
            if (!stopped) await api.post(`${base}/results`, { commandId: cmd.id, ok: true, result });
          } catch (e) {
            const problem = e as { code?: string; message?: string; retryable?: boolean };
            if (!stopped) await api.post(`${base}/results`, { commandId: cmd.id, ok: false, error: { code: problem.code ?? 'UNAVAILABLE', message: problem.message ?? String(e), retryable: problem.retryable ?? false } });
          }
        } catch (e) {
          if (!stopped) { setError(String(e)); if (!(e instanceof ApiError && e.status === 404)) await new Promise(resolve => setTimeout(resolve, 1000)); else break; }
        }
      }
    };
    void poll();
    return () => { stopped = true; ready.current = false; controller.current = null; c.dispose(); };
  }, [base, origin, data]);
  useEffect(() => { if (ready.current && controller.current && data) controller.current.load({ ...data, profile }); }, [profile, data]);
  return <section><h1>Preview</h1>{error && <p role="alert">{error}</p>}<label>Device <select value={profile} onChange={e => setProfile(e.target.value as PreviewProfile)}><option value="watch">Watch</option><option value="iphone">iPhone</option><option value="android">Android</option></select></label> <button onClick={() => controller.current?.reset()}>Reset</button><div style={{ margin: '1rem 0', width: SIZES[profile].width, height: SIZES[profile].height, boxSizing: 'content-box', border: '12px solid #222', borderRadius: 28, overflow: 'hidden' }}>{origin && <iframe ref={frame} title="App preview" sandbox="allow-scripts" src={buildPreviewUrl(origin)} style={{ width:'100%', height:'100%', border:0 }}/>}</div><h2>Logs</h2><pre style={{ fontFamily:'monospace', fontSize:12, maxHeight:240, overflow:'auto' }}>{logs.join('\n')}</pre></section>;
}
