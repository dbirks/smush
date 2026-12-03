import { backend } from '@smush/sdk';
import { node, ui } from '@smush/ui';
import type { Handler } from '@smush/ui';

interface Note {
  id: string;
  text: string;
}

/**
 * Backend Demo (EX-01): script UI talking to this app's own WASM-JS backend
 * through `backend.request`. The handler lives in `backend/handler.ts`; the
 * device never reaches the server directly and the backend sees only this
 * app's store.
 */
export default async function main(): Promise<void> {
  const root = ui.createRoot();
  let text = '';
  let notes: Note[] = [];
  let status = 'Loading';

  // Raw-script handlers are typed by @smush/ui's Handler contract.
  const onTextChange: Handler = event => {
    text = String(event?.value ?? '');
  };

  function render(): void {
    root.render(
      node('Screen', { title: 'Notes' }, [
        node('VStack', { spacing: 12 }, [
          node('TextInput', {
            value: text,
            placeholder: 'New note',
            testId: 'text',
            onChange: onTextChange,
          }),
          node('Button', {
            label: 'Add note',
            testId: 'add',
            key: 'add',
            onPress: () => {
              void add();
            },
          }),
          node('Text', { text: status, testId: 'status', lineLimit: 2, style: { fontSize: 'caption', color: 'textSecondary' } }),
          ...notes.map((note, index) => node('Text', { text: note.text, testId: `note-${index}`, key: note.id, lineLimit: 2 })),
        ]),
      ]),
    );
  }

  async function refresh(): Promise<void> {
    try {
      const response = await backend.request({ method: 'GET', path: '/notes' });
      notes = notesOf(response.body);
      status = response.status === 200 ? `${String(notes.length)} notes` : `Backend said ${String(response.status)}`;
    } catch (err: unknown) {
      status = `Not loaded: ${codeOf(err)}`;
    }
    render();
  }

  async function add(): Promise<void> {
    if (text.trim() === '') {
      status = 'Type something first';
      render();
      return;
    }
    try {
      const response = await backend.request({ method: 'POST', path: '/notes', body: { text: text.trim() } });
      const created = response.body as { id?: unknown };
      text = '';
      await refresh();
      // The acknowledgement survives the list refresh, so the user sees what happened.
      status = typeof created.id === 'string' ? `Saved ${created.id}` : `Backend said ${String(response.status)}`;
    } catch (err: unknown) {
      status = `Not saved: ${codeOf(err)}`;
    }
    render();
  }

  await refresh();
}

/** Narrow the JSON body the backend returned (it arrives as JSON, not types). */
function notesOf(body: unknown): Note[] {
  const rows = (body as { notes?: unknown }).notes;
  if (!Array.isArray(rows)) return [];
  return rows
    .filter((row): row is Note => typeof row === 'object' && row !== null && typeof (row as Note).text === 'string')
    .map(row => ({ id: String(row.id ?? ''), text: String(row.text) }));
}

/** Registry error codes surface as `…: CODE` (SDK-04). */
function codeOf(err: unknown): string {
  return typeof err === 'object' && err !== null && 'code' in err ? String((err as { code: unknown }).code) : 'INTERNAL';
}
