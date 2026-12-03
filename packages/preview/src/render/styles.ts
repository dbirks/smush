export const PREVIEW_STYLES = `
:root {
  --smush-accent: #8b8bf0;
  --smush-danger: #ef4444;
  --smush-success: #22c55e;
  --smush-warning: #f59e0b;
  --smush-font: -apple-system, BlinkMacSystemFont, "SF Pro Text", "SF Compact", "Segoe UI", Roboto, system-ui, sans-serif;
}

* {
  box-sizing: border-box;
}

html, body {
  margin: 0;
  padding: 0;
  width: 100%;
  height: 100%;
  background: #101116;
  color: #f4f4f6;
  font-family: var(--smush-font);
  -webkit-font-smoothing: antialiased;
}

#smush-preview-root {
  min-height: 100%;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: 16px;
  gap: 10px;
}

.smush-preview-banner {
  font-size: 11px;
  letter-spacing: 0.04em;
  text-transform: uppercase;
  color: #a1a1aa;
  background: rgba(255, 255, 255, 0.06);
  border: 1px solid rgba(255, 255, 255, 0.12);
  border-radius: 999px;
  padding: 4px 10px;
  white-space: nowrap;
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
}

/*
 * Watch profile (W-02): 184x224 CSS px, so the badge must not wrap. It renders
 * as one 14px line pinned top-center over a 2px transparent margin (16px of
 * chrome total) inside the screen column; the viewport below keeps the
 * remaining 208px of screen height. The full wording stays as aria-label.
 */
.smush-device-screen[data-profile="watch"] .smush-preview-banner {
  flex: 0 0 auto;
  height: 14px;
  line-height: 14px;
  margin: 2px auto 0;
  padding: 0;
  border: 0;
  border-radius: 0;
  background: transparent;
  color: #d4d4d8;
  font-size: 9px;
  letter-spacing: 0.04em;
  text-transform: uppercase;
  white-space: nowrap;
  overflow: visible;
  text-overflow: clip;
  text-align: center;
  pointer-events: none;
  text-shadow: 0 0 3px #000, 0 1px 2px #000;
}

.smush-device-bezel {
  position: relative;
  display: flex;
  align-items: center;
  justify-content: center;
  background: #1c1d24;
  box-shadow: 0 20px 50px rgba(0, 0, 0, 0.55), inset 0 0 0 2px rgba(255, 255, 255, 0.08);
  transition: transform 0.12s ease, box-shadow 0.12s ease;
}

.smush-device-bezel.smush-haptic-pulse {
  transform: scale(1.015);
  box-shadow: 0 0 0 4px rgba(139, 139, 240, 0.5), 0 20px 50px rgba(0, 0, 0, 0.55);
}

.smush-device-bezel[data-profile="watch"] {
  padding: 18px;
  border-radius: 40px;
}

.smush-device-bezel[data-profile="iphone"] {
  padding: 14px;
  border-radius: 44px;
}

.smush-device-bezel[data-profile="android"] {
  padding: 12px;
  border-radius: 32px;
}

.smush-device-screen {
  position: relative;
  overflow: hidden;
  display: flex;
  flex-direction: column;
}

.smush-device-screen[data-profile="watch"] {
  width: 184px;
  height: 224px;
  border-radius: 26px;
  background: #000000;
  color: #ffffff;
  font-size: 15px;
  line-height: 1.25;
  --accent: #8b8bf0;
  --primary: #8b8bf0;
  --secondary: #a1a1aa;
  --danger: #ff453a;
  --success: #30d158;
  --warning: #ffd60a;
  --muted: #636366;
  --background: #000000;
  --surface: #1c1c1e;
  --text: #ffffff;
  --textSecondary: #98989d;
}

.smush-device-screen[data-profile="iphone"],
.smush-device-screen[data-profile="android"] {
  background: #f5f5f7;
  color: #111116;
  font-size: 16px;
  line-height: 1.35;
  --accent: #8b8bf0;
  --primary: #8b8bf0;
  --secondary: #6b7280;
  --danger: #dc2626;
  --success: #16a34a;
  --warning: #d97706;
  --muted: #9ca3af;
  --background: #f5f5f7;
  --surface: #ffffff;
  --text: #111116;
  --textSecondary: #6b7280;
}

.smush-device-screen[data-profile="iphone"] {
  width: 390px;
  height: 844px;
  border-radius: 34px;
}

.smush-device-screen[data-profile="android"] {
  width: 412px;
  height: 915px;
  border-radius: 24px;
  background: #fafafa;
  --background: #fafafa;
}

.smush-screen-viewport {
  flex: 1 1 auto;
  overflow-y: auto;
  overflow-x: hidden;
  display: flex;
  flex-direction: column;
}

.smush-node-Screen {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-height: 100%;
  padding: 10px;
  gap: 8px;
}

.smush-device-screen[data-profile="iphone"] .smush-node-Screen,
.smush-device-screen[data-profile="android"] .smush-node-Screen {
  padding: 16px;
  gap: 12px;
}

.smush-screen-title {
  font-weight: 600;
  font-size: 14px;
  padding-bottom: 4px;
  border-bottom: 1px solid rgba(128, 128, 128, 0.2);
}

.smush-device-screen[data-profile="iphone"] .smush-screen-title,
.smush-device-screen[data-profile="android"] .smush-screen-title {
  font-size: 20px;
  padding-bottom: 8px;
}

.smush-node-VStack {
  display: flex;
  flex-direction: column;
}

.smush-node-HStack {
  display: flex;
  flex-direction: row;
  align-items: center;
}

.smush-node-ZStack {
  position: relative;
  display: grid;
}

.smush-node-ZStack > * {
  grid-area: 1 / 1;
}

.smush-node-ScrollView {
  overflow: auto;
  flex: 1 1 auto;
}

.smush-node-Text {
  margin: 0;
  word-break: break-word;
}

.smush-node-Button {
  font-family: inherit;
  font-size: inherit;
  font-weight: 600;
  border: none;
  border-radius: 12px;
  padding: 8px 14px;
  min-height: 40px;
  cursor: pointer;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  background: var(--surface);
  color: var(--text);
  transition: opacity 0.12s ease, transform 0.08s ease;
}

.smush-device-screen[data-profile="watch"] .smush-node-Button {
  width: 100%;
  min-height: 44px;
  border-radius: 22px;
}

.smush-node-Button[data-role="primary"] {
  background: var(--accent);
  color: #ffffff;
}

.smush-node-Button[data-role="destructive"] {
  background: var(--danger);
  color: #ffffff;
}

.smush-node-Button[data-role="cancel"] {
  background: transparent;
  border: 1px solid var(--muted);
}

.smush-node-Button:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}

.smush-node-Button:active:not(:disabled) {
  transform: scale(0.98);
}

.smush-node-List {
  display: flex;
  flex-direction: column;
  gap: 6px;
  overflow-y: auto;
  flex: 1 1 auto;
}

.smush-node-Divider {
  border: none;
  border-top: 1px solid rgba(128, 128, 128, 0.28);
  margin: 4px 0;
  width: 100%;
}

.smush-node-Spacer {
  flex: 1 1 auto;
}

.smush-node-TextInput {
  width: 100%;
  font-family: inherit;
  font-size: inherit;
  padding: 8px 10px;
  border-radius: 10px;
  border: 1px solid rgba(128, 128, 128, 0.35);
  background: var(--surface);
  color: var(--text);
}

.smush-node-Toggle {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  cursor: pointer;
}

.smush-node-Picker {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.smush-node-Picker select {
  font-family: inherit;
  font-size: inherit;
  padding: 6px 8px;
  border-radius: 8px;
  border: 1px solid rgba(128, 128, 128, 0.35);
  background: var(--surface);
  color: var(--text);
}

.smush-node-Slider {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.smush-node-Progress {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.smush-node-Progress progress {
  width: 100%;
  accent-color: var(--accent);
}

.smush-node-NavigationLink {
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 10px 12px;
  border-radius: 10px;
  border: none;
  background: var(--surface);
  color: var(--text);
  font-family: inherit;
  font-size: inherit;
  cursor: pointer;
}

.smush-node-Modal-backdrop {
  position: absolute;
  inset: 0;
  background: rgba(0, 0, 0, 0.55);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 12px;
  z-index: 20;
}

.smush-node-Modal-card {
  width: 100%;
  max-height: 90%;
  overflow: auto;
  border-radius: 16px;
  background: var(--surface);
  color: var(--text);
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 8px;
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.45);
}

.smush-node-Modal-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-weight: 600;
}

.smush-node-EmptyState {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  text-align: center;
  padding: 16px 8px;
  gap: 6px;
  color: var(--textSecondary);
}

.smush-node-Image-placeholder {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding: 8px;
  border-radius: 8px;
  background: rgba(128, 128, 128, 0.16);
  color: var(--textSecondary);
  font-size: 12px;
}

.smush-unsupported-node {
  border: 1.5px dashed var(--warning);
  border-radius: 8px;
  padding: 6px 8px;
  font-size: 12px;
  color: var(--warning);
  background: rgba(245, 158, 11, 0.08);
}

.smush-diagnostic-panel {
  margin: 8px;
  padding: 10px;
  border-radius: 10px;
  border: 1px solid var(--danger);
  background: rgba(239, 68, 68, 0.12);
  color: #fecaca;
  font-size: 12px;
  white-space: pre-wrap;
  word-break: break-word;
}

.smush-device-screen[data-profile="iphone"] .smush-diagnostic-panel,
.smush-device-screen[data-profile="android"] .smush-diagnostic-panel {
  color: #991b1b;
}

.smush-waiting-state {
  margin: auto;
  padding: 16px;
  text-align: center;
  font-size: 12px;
  color: var(--textSecondary);
}
`;
