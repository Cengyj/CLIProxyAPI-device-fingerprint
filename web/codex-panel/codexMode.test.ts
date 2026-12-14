import { describe, expect, test } from 'bun:test';
import { parseConfigDocument } from '@/services/api/configYaml';
import {
  buildAuthFileFieldsPatch,
  matchesCodexEdit,
  type PrefixProxyEditorState,
} from '../src/features/authFiles/hooks/useAuthFilesPrefixProxyEditor';
import {
  readMode,
  readVisualMode,
  readCredentialMode,
  codexModes,
  codexModeInPatch,
  modeMatchesYaml,
  credentialModeTag,
  createModeReader,
  credentialModeIssue,
  canEditMode,
  matchesCodexGrant,
  configModeTag,
  canRecheckMode,
  sourceModeChange,
} from '@/services/api/codexMode';

const makeEditor = (json: Record<string, unknown>, weight: string): PrefixProxyEditorState => ({
  fileName: 'credential.json',
  fileInfoText: '',
  loading: false,
  saving: false,
  error: null,
  originalText: JSON.stringify(json),
  rawText: JSON.stringify(json),
  invalidContentPreview: '',
  json,
  providerKey: 'codex',
  prefix: '',
  proxyUrl: '',
  priority: '',
  weight,
  weightError: null,
  disableCooling: false,
  disableCoolingTouched: false,
  websockets: false,
  websocketsTouched: false,
  useSiwc: false,
  useSiwcTouched: false,
  usingApi: false,
  usingApiTouched: false,
  note: '',
  noteTouched: false,
  excludedModelsText: '',
  excludedModelsTouched: false,
  headersText: '',
  headersTouched: false,
  headersError: null,
});

describe('Codex mode confirmation', () => {
  test('invalid paths cannot confirm off or override an existing leaf', () => {
    for (const spelling of [
      'fingerprint: malformed',
      'fingerprint: {mode: device, mode: off}',
      'fingerprint.mode: off',
      'fingerprint.mode: device, fingerprint: {mode: off}',
    ]) {
      const raw = 'oauth: {providers: {codex: {' + spelling + '}}}';
      expect(readVisualMode(parseConfigDocument(raw))).toBeUndefined();
      expect(modeMatchesYaml('off', raw)).toBe(false);
    }
    expect(readCredentialMode({ 'codex_fingerprint.mode': 'full' })).toBeUndefined();
    expect(readCredentialMode({ codex_fingerprint: { 'mode.subfield': 'full' } })).toBeUndefined();
    for (const raw of [
      'oauth.providers: {codex: {fingerprint: {mode: full}}}',
      'oauth: {providers.codex: {fingerprint: {mode: full}}}',
      'oauth: {providers: {codex.fingerprint: {mode: session}}}',
      'oauth.providers.codex.fingerprint: {mode: device}',
    ]) {
      expect(readVisualMode(parseConfigDocument(raw))).toBeUndefined();
    }
    expect(readVisualMode(parseConfigDocument('{}'))).toBe('off');
    expect(
      readVisualMode(
        parseConfigDocument('oauth: {providers: {codex: {fingerprint: {mode: null}}}}')
      )
    ).toBe('');
  });
  const grant = { type: 'codex', access_token: 'fixture', account_id: 'test' };
  test('requires the file shape approved for OAuth editing', () => {
    expect(canEditMode(grant)).toBe(true);
    const siwc = { type: 'codex', use_siwc: true, siwc: { access_token: 'fixture' } };
    expect(canEditMode(siwc)).toBe(true);
    expect(matchesCodexGrant(siwc, { ...siwc, siwc: { access_token: 'replaced' } })).toBe(false);
    expect(canEditMode({ ...grant, siwc: { access_token: 'other' } })).toBe(true);
    expect(canEditMode({ ...grant, type: ['codex'] })).toBe(false);
    expect(canEditMode({ ...grant, auth_kind: ['oauth'] })).toBe(false);
    expect(canEditMode({ ...grant, type: undefined, provider: 'codex' })).toBe(false);
  });
  test('a matching choice cannot confirm a replacement grant', () => {
    expect(matchesCodexGrant(grant, { ...grant, note: 'new' })).toBe(true);
    for (const changed of [
      { access_token: 'alt' },
      { id_token: 'changed' },
      { account_id: 'other' },
      { chatgpt_user_id: 'new' },
      { api_key: 'fixture' },
      { type: 'other' },
    ])
      expect(matchesCodexGrant(grant, { ...grant, ...changed })).toBe(false);
  });
  test('only confirms the submitted fields of a mixed mode draft', () => {
    const editor = makeEditor(grant, '');
    editor.identity = { choice: 'off', refresh: async () => 'device' };
    editor.noteTouched = true;
    editor.note = 'attached';
    const patch = buildAuthFileFieldsPatch(editor, (key) => key);
    const saved = { ...grant, codex_fingerprint: { mode: 'off' }, note: 'attached' };
    expect(matchesCodexEdit(editor, patch, { ...saved, priority: 42 })).toBe(true);
    expect(matchesCodexEdit(editor, patch, { ...saved, note: 'replaced' })).toBe(false);
    expect(matchesCodexEdit(editor, patch, { ...saved, account_id: 'changed' })).toBe(false);
    expect(matchesCodexEdit(editor, patch, { ...saved, codex_fingerprint: { mode: true } })).toBe(
      false
    );
  });
  test('unacknowledged writes require a read-only check and safe messages', () => {
    for (const issue of [new Error('offline'), { status: 500 }, { status: 504 }])
      expect(credentialModeIssue(issue)).toBe('unconfirmed');
    expect(credentialModeIssue({ status: 412 })).toBe('changed');
    expect(credentialModeIssue({ status: 400 })).toBe('rejected');
  });
  test('config versions cannot be missing, weak or supplied by a proxy', () => {
    const valid = '"' + 'b'.repeat(64) + '"';
    expect(configModeTag(valid)).toBe(valid);
    for (const tag of ['', '*', '"proxy"', 'W/' + valid, null])
      expect(configModeTag(tag)).toBeUndefined();
  });
  const patch = { oauth: { providers: { codex: { fingerprint: { mode: 'off' } } } } };
  test('unversioned recovery or a changed body under an old tag cannot unlock a draft', () => {
    const a = '"' + 'a'.repeat(64) + '"';
    const b = '"' + 'b'.repeat(64) + '"';
    const check = (etag: string | null, yaml: string) =>
      canRecheckMode(a, 'original', { etag, yaml });
    expect(check(a, 'original')).toBe(true);
    expect(check(b, 'updated')).toBe(true);
    expect(check(a, 'updated')).toBe(false);
    expect(check(null, 'updated')).toBe(false);
    expect(check('W/' + b, 'updated')).toBe(false);
  });
  test('distinguishes a missing field from confirmed off', () => {
    expect(codexModeInPatch({})).toBeUndefined();
    expect(codexModeInPatch(patch)).toBe('off');
    expect(modeMatchesYaml('off', '{}')).toBe(false);
    expect(modeMatchesYaml('device', JSON.stringify(patch))).toBe(false);
    expect(modeMatchesYaml('off', JSON.stringify(patch))).toBe(true);
  });
  test('source and visual readback distinguish removing, disabling, changing and leaving the mode alone', () => {
    const disabled = JSON.stringify(patch);
    const full = disabled.replace('"off"', '"full"');
    expect(sourceModeChange('{}', disabled)).toBe('off');
    expect(sourceModeChange(disabled, full)).toBe('full');
    expect(sourceModeChange(disabled, '{}')).toBe('removed');
    expect(sourceModeChange(disabled, disabled + '\n# comment')).toBeUndefined();
    expect(sourceModeChange('{}', 'models: {}')).toBeUndefined();
    expect(modeMatchesYaml('removed', '{}')).toBe(true);
    expect(modeMatchesYaml('removed', disabled)).toBe(false);
    expect(modeMatchesYaml('removed', 'oauth.providers: {}')).toBe(false);
  });
  test('only a version issued by the Codex editor enables conditional writes', () => {
    const version = '"codex-fp-' + 'a'.repeat(64) + '"';
    expect(credentialModeTag(version)).toBe(version);
    for (const tag of [undefined, '*', 'W/' + version, '"proxy"', '']) {
      expect(credentialModeTag(tag)).toBeUndefined();
    }
  });
  test('conflicts and read failures are distinct', () => {
    expect(credentialModeIssue({ status: 412 }, 'read')).toBe('changed');
    expect(credentialModeIssue({ status: 404 }, 'read')).toBe('changed');
    expect(credentialModeIssue({ status: 400 }, 'read')).toBe('unconfirmed');
    expect(credentialModeIssue({ status: 503 }, 'read')).toBe('unconfirmed');
    expect(credentialModeIssue(new Error('offline'), 'read')).toBe('unconfirmed');
  });
  test('a focus event shares the pending inheritance check, never superseding it', async () => {
    const requests: Array<(mode: 'off' | 'device') => void> = [];
    const seen: string[] = [];
    const refresh = createModeReader(
      () => new Promise((resolve) => requests.push(resolve)),
      (mode) => seen.push(mode ?? 'unknown')
    );
    const opening = refresh();
    const verifying = refresh('fresh');
    const focus = refresh();
    expect(requests).toHaveLength(2);
    requests[1]('device');
    expect(await verifying).toBe('device');
    await focus;
    requests[0]('off');
    expect(await opening).toBeUndefined();
    expect(seen).toEqual(['device']);
    const next = refresh();
    expect(requests).toHaveLength(3);
    requests[2]('off');
    await next;
    expect(seen).toEqual(['device', 'off']);
  });
  test('an invalidation supersedes earlier reads and failed reads do not become off', async () => {
    const pending: Array<(mode: 'off' | 'device') => void> = [];
    const seen: string[] = [];
    const refresh = createModeReader(
      () => new Promise((resolve) => pending.push(resolve)),
      (mode) => seen.push(mode ?? 'unknown')
    );
    const saving = refresh('fresh');
    const changed = refresh('fresh');
    pending[0]('off');
    pending[1]('device');
    expect(await saving).toBeUndefined();
    expect(await changed).toBe('device');
    expect(seen).toEqual(['device']);
    const unavailable = createModeReader(
      async () => {
        throw new Error('offline');
      },
      (mode) => seen.push(mode ?? 'unknown')
    );
    expect(await unavailable()).toBeUndefined();
    expect(seen).toEqual(['device', 'unknown']);
  });
});

describe('Codex OAuth mode overrides', () => {
  const refresh = async () => undefined;
  const oauth = {
    type: 'codex',
    access_token: 'fixture',
    codex_fingerprint: {
      mode: ' device ',
      identity_profile: 'legacy-v1',
      seed: 'unchanged',
      extra: 42,
    },
  };
  const patch = (editor: PrefixProxyEditorState) => buildAuthFileFieldsPatch(editor, (key) => key);

  test('the four exact spellings match the v8 parser', () => {
    expect(codexModes).toEqual(['off', 'device', 'session', 'full']);
    for (const mode of ['off', 'device', 'session', 'full']) {
      expect(readMode('  ' + mode + '  ')).toBe(mode);
      expect(readCredentialMode({ codex_fingerprint: { mode } })).toBe(mode);
      expect(codexModeInPatch({ oauth: { providers: { codex: { fingerprint: { mode } } } } })).toBe(
        mode
      );
    }
    for (const value of ['', ' ', 'DEVICE', 'On', 'inherit', true, 1, {}, []]) {
      expect(readMode(value)).toBeUndefined();
      expect(readCredentialMode({ codex_fingerprint: { mode: value } })).toBeUndefined();
    }
    for (const value of [undefined, null, {}, { mode: null }]) {
      expect(readCredentialMode({ codex_fingerprint: value })).toBe('inherit');
    }
  });

  test('only the leaf changes, an explicit off is distinct from inheritance', () => {
    const original = JSON.stringify(oauth);
    const editing = makeEditor(oauth, '');
    expect(patch(editing)).toEqual({});
    for (const choice of ['device', 'off', 'session', 'full', 'inherit'] as const) {
      editing.identity = { choice, refresh };
      const val = choice === 'inherit' ? null : choice;
      const delta = patch(editing);
      expect(delta).toEqual(choice === 'device' ? {} : { 'codex_fingerprint.mode': val });
      if (choice !== 'device') {
        const updated = { ...oauth, codex_fingerprint: { ...oauth.codex_fingerprint, mode: val } };
        expect(matchesCodexEdit(editing, delta, updated)).toBe(true);
        expect(matchesCodexEdit(editing, delta, oauth)).toBe(false);
      }
    }
    editing.noteTouched = true;
    editing.note = 'kept';
    expect(patch(editing)).toEqual({ 'codex_fingerprint.mode': null, note: 'kept' });
    expect(JSON.stringify(oauth)).toBe(original);
    const inherited = makeEditor({ type: 'codex', refresh_token: 'fixture' }, '');
    inherited.identity = { refresh, choice: 'off' };
    expect(patch(inherited)).toEqual({ 'codex_fingerprint.mode': 'off' });
  });

  test.each([
    { type: 'codex' },
    { ...oauth, api_key: 'test' },
    { ...oauth, 'api-key': 'key' },
    { ...oauth, auth_kind: 'api-key' },
    { ...oauth, type: 'other' },
  ])('skip ineligible file %#', (json) => {
    const editing = makeEditor(json, '');
    editing.identity = { refresh, choice: 'full' };
    expect(patch(editing)).toEqual({});
  });
  test('preserve invalid overrides until a deliberate selection', () => {
    const editing = makeEditor({ ...oauth, codex_fingerprint: { mode: 123 } }, '');
    editing.identity = { refresh };
    expect(patch(editing)).toEqual({});
    editing.identity = { refresh, choice: 'inherit' };
    expect(patch(editing)).toEqual({ 'codex_fingerprint.mode': null });
  });
});
