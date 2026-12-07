import { describe, expect, test } from 'bun:test';
import {
  buildAuthFileFieldsPatch,
  buildPrefixProxyUpdatedText,
  type PrefixProxyEditorState,
} from '../src/features/authFiles/hooks/useAuthFilesPrefixProxyEditor';
import {
  readAuthFileDisableCooling,
  readAuthFileUseSiwc,
  supportsAuthFileSiwc,
} from '../src/features/authFiles/constants';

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

const resolveError = (key: string) => key;

describe('auth-file fingerprint mode patch', () => {
  const modeEditor = (
    json: Record<string, unknown>,
    choice: NonNullable<PrefixProxyEditorState['codexConvergence']>['choice'],
    overrides: Partial<NonNullable<PrefixProxyEditorState['codexConvergence']>> = {}
  ): PrefixProxyEditorState => ({
    ...makeEditor(json, ''),
    codexConvergence: {
      summary: {
        credentialMode:
          json.codex_convergence_mode === 'device' || json.codex_convergence_mode === 'off'
            ? json.codex_convergence_mode
            : null,
        globalMode: 'off',
        effectiveMode: 'off',
        source: json.codex_convergence_mode ? 'credential' : 'global',
        editable: true,
      },
      choice,
      touched: true,
      ...overrides,
    },
  });

  test.each(['off', 'device'] as const)(
    'patches %s with other settings and preserves source JSON',
    (mode) => {
      const original = {
        access_token: 'synthetic-only',
        note: 'keep',
        siwc: { access_token: 'nested-only' },
      };
      const snapshot = JSON.stringify(original);
      const editor = {
        ...modeEditor(original, mode),
        useSiwc: true,
        useSiwcTouched: true,
        note: 'edited',
        noteTouched: true,
      };
      expect(buildAuthFileFieldsPatch(editor, resolveError)).toEqual({
        codex_convergence_mode: mode,
        use_siwc: true,
        note: 'edited',
      });
      expect(JSON.parse(buildPrefixProxyUpdatedText(editor, resolveError))).toEqual({
        ...original,
        codex_convergence_mode: mode,
        use_siwc: true,
        note: 'edited',
      });
      expect(JSON.stringify(original)).toBe(snapshot);
    }
  );

  test.each(['off', 'device'] as const)(
    'restores inheritance from %s with null and removes the preview key',
    (mode) => {
      const original = { codex_convergence_mode: mode, access_token: 'synthetic-only' };
      const editor = modeEditor(original, 'inherit');
      expect(buildAuthFileFieldsPatch(editor, resolveError)).toEqual({
        codex_convergence_mode: null,
      });
      expect(JSON.parse(buildPrefixProxyUpdatedText(editor, resolveError))).toEqual({
        access_token: 'synthetic-only',
      });
      expect(original.codex_convergence_mode).toBe(mode);
    }
  );

  test.each([undefined, null, ''])('does not rewrite already inherited value %s', (mode) => {
    const original = mode === undefined ? {} : { codex_convergence_mode: mode };
    const editor = modeEditor(original, 'inherit');
    expect(buildAuthFileFieldsPatch(editor, resolveError)).toEqual({});
    expect(JSON.parse(buildPrefixProxyUpdatedText(editor, resolveError))).toEqual(original);
  });

  test('ignores untouched, unchanged, unavailable and non-Codex choices', () => {
    const original = { codex_convergence_mode: 'off' };
    expect(
      buildAuthFileFieldsPatch(modeEditor(original, 'device', { touched: false }), resolveError)
    ).toEqual({});
    expect(buildAuthFileFieldsPatch(modeEditor(original, 'off'), resolveError)).toEqual({});
    const unavailable = modeEditor(original, 'device');
    unavailable.codexConvergence!.summary.editable = false;
    expect(buildAuthFileFieldsPatch(unavailable, resolveError)).toEqual({});
    expect(
      buildAuthFileFieldsPatch(
        { ...modeEditor(original, 'device'), providerKey: 'claude' },
        resolveError
      )
    ).toEqual({});
  });

  test('an unavailable mode observation does not block unrelated edits', () => {
    const editor = {
      ...makeEditor({ codex_convergence_mode: 'device' }, ''),
      note: 'edited',
      noteTouched: true,
    };
    expect(buildAuthFileFieldsPatch(editor, resolveError)).toEqual({ note: 'edited' });
    expect(JSON.parse(buildPrefixProxyUpdatedText(editor, resolveError))).toEqual({
      codex_convergence_mode: 'device',
      note: 'edited',
    });
  });

  test('requires an explicit choice to repair an invalid policy, including inheritance', () => {
    const original = { codex_convergence_mode: 'invalid' };
    const editor = modeEditor(original, '');
    editor.codexConvergence!.summary.source = 'invalid_credential_policy';
    expect(buildAuthFileFieldsPatch(editor, resolveError)).toEqual({});
    expect(JSON.parse(buildPrefixProxyUpdatedText(editor, resolveError))).toEqual(original);
    editor.codexConvergence!.choice = 'inherit';
    expect(buildAuthFileFieldsPatch(editor, resolveError)).toEqual({
      codex_convergence_mode: null,
    });
    expect(JSON.parse(buildPrefixProxyUpdatedText(editor, resolveError))).toEqual({});
  });
});

describe('auth-file SIWC toggle', () => {
  test('is Codex-only and reads stored boolean-compatible values', () => {
    expect(supportsAuthFileSiwc('codex')).toBe(true);
    expect(supportsAuthFileSiwc('claude')).toBe(false);
    expect(readAuthFileUseSiwc({})).toBe(false);
    expect(readAuthFileUseSiwc({ use_siwc: false })).toBe(false);
    expect(readAuthFileUseSiwc({ use_siwc: true })).toBe(true);
    expect(readAuthFileUseSiwc({ use_siwc: 'true' })).toBe(true);
  });

  test('disables SIWC without touching binding data or outer credentials', () => {
    const json = { use_siwc: true, siwc: { access_token: 'test-only' }, note: 'keep' };
    const original = JSON.stringify(json);
    const editor = { ...makeEditor(json, ''), useSiwcTouched: true };
    expect(buildAuthFileFieldsPatch(editor, resolveError)).toEqual({ use_siwc: false });
    expect(JSON.stringify(json)).toBe(original);
  });

  test('enables SIWC and ignores untouched, unchanged, or non-Codex state', () => {
    const editor = { ...makeEditor({}, ''), useSiwc: true, useSiwcTouched: true };
    expect(buildAuthFileFieldsPatch(editor, resolveError)).toEqual({ use_siwc: true });
    expect(buildAuthFileFieldsPatch({ ...editor, useSiwcTouched: false }, resolveError)).toEqual(
      {}
    );
    expect(buildAuthFileFieldsPatch({ ...editor, useSiwc: false }, resolveError)).toEqual({});
    expect(buildAuthFileFieldsPatch({ ...editor, providerKey: 'claude' }, resolveError)).toEqual(
      {}
    );
    expect(buildAuthFileFieldsPatch({ ...editor, json: { use_siwc: true } }, resolveError)).toEqual(
      {}
    );
  });
});

describe('auth-file credential weight patch', () => {
  test('writes numeric weight and uses null to restore the default', () => {
    expect(buildAuthFileFieldsPatch(makeEditor({}, '0'), resolveError)).toEqual({ weight: 0 });
    expect(buildAuthFileFieldsPatch(makeEditor({ weight: 5 }, ''), resolveError)).toEqual({
      weight: null,
    });
  });

  test('recognizes a numeric string in an existing auth file', () => {
    expect(buildAuthFileFieldsPatch(makeEditor({ weight: '7' }, '7'), resolveError)).toEqual({});
    expect(buildAuthFileFieldsPatch(makeEditor({ weight: '7' }, ''), resolveError)).toEqual({
      weight: null,
    });
  });

  test('rejects invalid and oversized values before PATCH', () => {
    expect(() => buildAuthFileFieldsPatch(makeEditor({}, '1.5'), resolveError)).toThrow(
      'auth_files.weight_invalid_integer'
    );
    expect(() => buildAuthFileFieldsPatch(makeEditor({}, '1000001'), resolveError)).toThrow(
      'auth_files.weight_invalid_max'
    );
  });
});

describe('auth-file disable cooling patch', () => {
  test('reads canonical and legacy boolean-compatible metadata', () => {
    expect(readAuthFileDisableCooling({ disable_cooling: 'true' })).toBe(true);
    expect(readAuthFileDisableCooling({ 'disable-cooling': 1 })).toBe(true);
    expect(
      readAuthFileDisableCooling({ disable_cooling: 'invalid', 'disable-cooling': true })
    ).toBe(true);
    expect(readAuthFileDisableCooling({ disable_cooling: false, 'disable-cooling': true })).toBe(
      false
    );
  });

  test('writes the canonical field when enabling the per-credential override', () => {
    const editor = {
      ...makeEditor({}, ''),
      disableCooling: true,
      disableCoolingTouched: true,
    };

    expect(buildAuthFileFieldsPatch(editor, resolveError)).toEqual({ disable_cooling: true });
  });

  test('preserves the legacy field name and writes false when disabling it', () => {
    const editor = {
      ...makeEditor({ 'disable-cooling': true }, ''),
      disableCooling: false,
      disableCoolingTouched: true,
    };

    expect(buildAuthFileFieldsPatch(editor, resolveError)).toEqual({ 'disable-cooling': false });
  });

  test('does not patch an untouched or unchanged override', () => {
    expect(
      buildAuthFileFieldsPatch(makeEditor({ disable_cooling: true }, ''), resolveError)
    ).toEqual({});
    expect(
      buildAuthFileFieldsPatch(
        {
          ...makeEditor({ disable_cooling: 'true' }, ''),
          disableCooling: true,
          disableCoolingTouched: true,
        },
        resolveError
      )
    ).toEqual({});
  });
});

describe('auth-file excluded models patch', () => {
  test('writes normalized model patterns to the canonical field', () => {
    const editor = {
      ...makeEditor({}, ''),
      excludedModelsText: ' gpt-5-*\nGPT-5-*\nclaude-opus ',
      excludedModelsTouched: true,
    };

    expect(buildAuthFileFieldsPatch(editor, resolveError)).toEqual({
      excluded_models: ['gpt-5-*', 'claude-opus'],
    });
  });

  test('preserves the legacy hyphenated field name', () => {
    const editor = {
      ...makeEditor({ 'excluded-models': ['old-model'] }, ''),
      excludedModelsText: 'new-model',
      excludedModelsTouched: true,
    };

    expect(buildAuthFileFieldsPatch(editor, resolveError)).toEqual({
      'excluded-models': ['new-model'],
    });
  });

  test('clears exclusions with an empty array and ignores untouched values', () => {
    const original = { excluded_models: ['gpt-5-*'] };
    expect(buildAuthFileFieldsPatch(makeEditor(original, ''), resolveError)).toEqual({});
    expect(
      buildAuthFileFieldsPatch(
        {
          ...makeEditor(original, ''),
          excludedModelsText: '',
          excludedModelsTouched: true,
        },
        resolveError
      )
    ).toEqual({ excluded_models: [] });
  });
});
