import { afterEach, beforeEach, describe, expect, test } from 'bun:test';
import axios, { type AxiosAdapter, type AxiosInstance } from 'axios';
import { apiClient } from '@/services/api/client';
import {
  captureCodexConvergence,
  normalizeCodexConvergence,
} from '@/services/api/codexConvergence';
import type { CodexConvergenceMode } from '@/types/codexConvergence';

const instance = (apiClient as unknown as { instance: AxiosInstance }).instance;
const originalAdapter = axios.defaults.adapter;
const originalInstanceAdapter = instance.defaults.adapter;
const originalWindow = Object.getOwnPropertyDescriptor(globalThis, 'window');
const file = { name: 'synthetic-codex.json', authIndex: 'fixture-index' };
const off = { credentialMode: null, source: 'global' };
const metadata = (
  own: CodexConvergenceMode | null,
  global: CodexConvergenceMode,
  effective: CodexConvergenceMode,
  source: string
) => ({
  credential_mode: own,
  global_mode: global,
  effective_mode: effective,
  source,
  editable: true,
  scope: 'ordinary_codex_oauth',
});
const row = (summary: ReturnType<typeof metadata>) => ({
  files: [
    {
      name: file.name,
      id: 'safe-current-id',
      auth_index: file.authIndex,
      codex_convergence: summary,
    },
  ],
});
const install = (adapter: AxiosAdapter) => {
  // Capture both the shared client and all connection-pinned clients; never send a real request.
  axios.defaults.adapter = adapter;
  instance.defaults.adapter = adapter;
};

beforeEach(() => {
  Object.defineProperty(globalThis, 'window', {
    configurable: true,
    value: { dispatchEvent: () => true },
  });
  apiClient.setConfig(
    { apiBase: 'https://synthetic.invalid', managementKey: 'fixture-only' },
    { newSession: true }
  );
});
afterEach(() => {
  axios.defaults.adapter = originalAdapter;
  instance.defaults.adapter = originalInstanceAdapter;
  apiClient.setConfig({ apiBase: '', managementKey: '' });
  if (originalWindow) Object.defineProperty(globalThis, 'window', originalWindow);
  else Reflect.deleteProperty(globalThis, 'window');
});

describe('safe Codex mode metadata', () => {
  test.each([
    ['off', null, 'off', 'global'],
    ['off', 'off', 'off', 'credential'],
    ['off', 'device', 'device', 'credential'],
    ['device', null, 'device', 'global'],
    ['device', 'off', 'off', 'credential'],
    ['device', 'device', 'device', 'credential'],
  ] as const)(
    'reads global=%s credential=%s as %s from %s',
    async (global, own, effective, source) => {
      const calls: string[] = [];
      install(async (config) => {
        calls.push(`${config.method} ${config.url}`);
        expect(config.params).toEqual({ name: file.name, auth_index: file.authIndex });
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: row(metadata(own, global, effective, source)),
        };
      });
      expect((await captureCodexConvergence().readCredential(file)).summary).toEqual({
        credentialMode: own,
        globalMode: global,
        effectiveMode: effective,
        source,
        editable: true,
      });
      expect(calls).toEqual(['get /credentials']);
    }
  );

  test('normalizes only policy metadata and never converts a missing response to off', () => {
    const valid = metadata(null, 'off', 'off', 'global');
    expect(normalizeCodexConvergence({ ...valid, access_token: 'discard-me' })).toEqual({
      credentialMode: null,
      globalMode: 'off',
      effectiveMode: 'off',
      source: 'global',
      editable: true,
    });
    for (const value of [
      undefined,
      null,
      {},
      '<html>Login</html>',
      { ...valid, effective_mode: 'full' },
    ]) {
      expect(normalizeCodexConvergence(value)).toBeUndefined();
    }
    for (const own of [undefined, null, '']) {
      expect(
        normalizeCodexConvergence({ ...valid, credential_mode: own })?.credentialMode
      ).toBeNull();
    }
  });

  test.each(['empty', 'ambiguous', 'wrong-name'])(
    'rejects %s credential lookup without a token-file fallback',
    async (kind) => {
      const valid = row(metadata(null, 'off', 'off', 'global'));
      const data =
        kind === 'empty'
          ? { files: [] }
          : kind === 'ambiguous'
            ? { files: [valid.files[0], valid.files[0]] }
            : { files: [{ ...valid.files[0], name: 'other.json' }] };
      const calls: string[] = [];
      install(async (config) => {
        calls.push(config.url!);
        return { config, status: 200, statusText: 'OK', headers: {}, data };
      });
      await expect(captureCodexConvergence().readCredential(file)).rejects.toMatchObject({
        code: 'metadata_unavailable',
      });
      expect(calls).toEqual(['/credentials']);
    }
  );
});

describe('credential field-only save', () => {
  test('saves the mode and other editor fields together in one guarded PATCH', async () => {
    const calls: string[] = [];
    let saved = false;
    install(async (config) => {
      calls.push(`${config.method} ${config.url}`);
      if (config.method === 'patch') {
        expect(JSON.parse(config.data)).toEqual({
          name: 'safe-current-id',
          codex_convergence_mode: 'device',
          note: 'edited together',
          use_siwc: false,
        });
        saved = true;
      } else {
        expect(config.params).toEqual({ name: file.name, auth_index: file.authIndex });
      }
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: row(
          saved
            ? metadata('device', 'off', 'device', 'credential')
            : metadata(null, 'off', 'off', 'global')
        ),
      };
    });
    const fields = { note: 'edited together', use_siwc: false };
    const result = await captureCodexConvergence().saveCredential(file, 'device', off, fields);
    expect(result.credentialMode).toBe('device');
    expect(calls).toEqual(['get /credentials', 'patch /credentials/fields', 'get /credentials']);
    expect(fields).toEqual({ note: 'edited together', use_siwc: false });
  });

  test.each(['off', 'device', null] as const)(
    'saves %s without reading or rewriting credential tokens',
    async (choice) => {
      let read = 0;
      const calls: string[] = [];
      install(async (config) => {
        calls.push(`${config.method} ${config.url}`);
        if (config.method === 'patch') {
          expect(JSON.parse(config.data)).toEqual({
            name: 'safe-current-id',
            codex_convergence_mode: choice,
          });
        } else read++;
        const own = read === 1 ? 'device' : choice;
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: row(metadata(own, 'off', own ?? 'off', own ? 'credential' : 'global')),
        };
      });
      const result = await captureCodexConvergence().saveCredential(file, choice, {
        credentialMode: 'device',
        source: 'credential',
      });
      expect(result.credentialMode).toBe(choice);
      expect(calls).toEqual(['get /credentials', 'patch /credentials/fields', 'get /credentials']);
    }
  );

  test.each(['changed', 'not-editable', 'unconfirmed'])('rejects %s saves', async (scenario) => {
    const methods: string[] = [];
    install(async (config) => {
      methods.push(config.method!);
      const value = metadata(scenario === 'changed' ? 'off' : null, 'off', 'off', 'global');
      if (scenario === 'not-editable') value.editable = false;
      return { config, status: 200, statusText: 'OK', headers: {}, data: row(value) };
    });
    const expected =
      scenario === 'changed' ? { credentialMode: 'device' as const, source: 'credential' } : off;
    await expect(
      captureCodexConvergence().saveCredential(file, 'device', expected, {
        note: 'edited together',
      })
    ).rejects.toMatchObject({
      code:
        scenario === 'changed'
          ? 'changed'
          : scenario === 'not-editable'
            ? 'unavailable'
            : 'readback_changed',
    });
    expect(methods.filter((method) => method === 'patch').length).toBe(
      scenario === 'unconfirmed' ? 1 : 0
    );
  });

  test('can repair invalid credential policy to inheritance but requires a valid readback', async () => {
    let reads = 0;
    install(async (config) => {
      if (config.method === 'get') reads++;
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: row(
          metadata(null, 'device', 'device', reads === 1 ? 'invalid_credential_policy' : 'global')
        ),
      };
    });
    const saved = await captureCodexConvergence().saveCredential(file, null, {
      credentialMode: null,
      source: 'invalid_credential_policy',
    });
    expect(saved.source).toBe('global');
    expect(saved.effectiveMode).toBe('device');
  });
});

describe('connection and editor lifetime', () => {
  test('changing connection during the preflight sends no mutation', async () => {
    const started = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const calls: string[] = [];
    install(async (config) => {
      calls.push(config.method!);
      started.resolve();
      await release.promise;
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: { etag: '"v1"' },
        data: row(metadata(null, 'off', 'off', 'global')),
      };
    });
    const editor = captureCodexConvergence();
    const pending = editor.saveCredential(file, 'device', off);
    const settled = pending.then(
      () => undefined,
      (error) => error
    );
    await started.promise;
    apiClient.setConfig({
      apiBase: 'https://replacement.invalid',
      managementKey: 'replacement-only',
    });
    apiClient.setConfig({ apiBase: 'https://synthetic.invalid', managementKey: 'fixture-only' });
    release.resolve();
    expect(await settled).toMatchObject({ name: 'AbortError' });
    expect(calls).toEqual(['get']);
  });

  test('an invalidated editor sends no reads or writes', async () => {
    let calls = 0;
    install(async () => {
      calls++;
      throw new Error('unexpected request');
    });
    const editor = captureCodexConvergence(() => false);
    await expect(editor.saveCredential(file, 'device', off)).rejects.toMatchObject({
      name: 'AbortError',
    });
    expect(calls).toBe(0);
  });
});
