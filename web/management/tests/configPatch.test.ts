import { afterEach, describe, expect, spyOn, test } from 'bun:test';
import {
  applyConfigPatch,
  buildConfigPatch,
  hasConfigPatchChanges,
} from '../src/services/api/configPatch';
import { apiClient } from '../src/services/api/client';
import { runVisualConfig } from './helpers/visualConfig';

describe('buildConfigPatch', () => {
  test('real visual edits never upload untouched unknown configuration', () => {
    const before = 'plugins: {configs: {example: {secret: unchanged}}}\nserver: {port: 8317}\n';
    const visual = runVisualConfig(before, [{ port: '9000', debug: true }]);
    expect(buildConfigPatch(before, visual.applyVisualChangesToYaml(before))).toEqual({
      patch: { server: { port: 9000 }, observability: { logs: { debug: true } } },
      deletions: [],
    });
  });

  test('clearing visual Payload rules deletes only that rule list, not the payload section', () => {
    const before = `requests:
  payload:
    default:
      - models: [{name: example}]
        params: {temperature: 1}
    override:
      - models: [{name: example}]
        params: {stream: true}
    future-setting: keep
`;
    const visual = runVisualConfig(before, [{ payloadDefaultRules: [] }]);
    expect(buildConfigPatch(before, visual.applyVisualChangesToYaml(before))).toEqual({
      patch: {},
      deletions: [['requests', 'payload', 'default']],
    });
  });

  test('editing client keys replaces only the key list, not the access section', () => {
    const before = 'access: {api-keys: [fixture-old], future-setting: keep}\n';
    const visual = runVisualConfig(before, [{ apiKeysText: 'fixture-new\nfixture-second' }]);
    expect(buildConfigPatch(before, visual.applyVisualChangesToYaml(before))).toEqual({
      patch: { access: { 'api-keys': ['fixture-new', 'fixture-second'] } },
      deletions: [],
    });
  });

  test('nested edits keep siblings out of payload, and pruning deletes original leaves', () => {
    expect(
      buildConfigPatch(
        'a: {x: 1, keep: 2}\nb: {deep: {leaf: 3}, empty: {}, list: [1, 2]}',
        'a: {x: 4, keep: 2}'
      )
    ).toEqual({
      patch: { a: { x: 4 } },
      deletions: [
        ['b', 'deep', 'leaf'],
        ['b', 'empty'],
        ['b', 'list'],
      ],
    });
  });

  test('arrays replace whole, including object elements and empty arrays', () => {
    expect(buildConfigPatch('a: [{x: 1, y: 2}]\nb: [1]', 'a: [{x: 1}]\nb: []')).toEqual({
      patch: { a: [{ x: 1 }], b: [] },
      deletions: [],
    });
  });

  test('null is a value, never deletion; false, zero and empty strings survive', () => {
    expect(
      buildConfigPatch('a: 1\nb: true\nc: 2\nd: text\ne: null', 'a: null\nb: false\nc: 0\nd: ""')
    ).toEqual({
      patch: { a: null, b: false, c: 0, d: '' },
      deletions: [['e']],
    });
  });

  test('empty maps and type replacements follow recursive PATCH semantics', () => {
    expect(
      buildConfigPatch('a: {x: 1}\nb: null\nc: {}\nd: {x: 1}', 'a: {}\nb: {}\ne: {}\nd: null')
    ).toEqual({
      patch: { b: {}, e: {}, d: null },
      deletions: [['c']],
      emptyMaps: [['a']],
    });
    expect(buildConfigPatch('a: [1]', 'a: {x: 1}').patch).toEqual({ a: { x: 1 } });
  });

  test('semantic equality ignores comments, key order, scalar spelling and aliases', () => {
    const plan = buildConfigPatch(
      'a: &a {x: 1, y: true}\nb: *a',
      '# comment\nb: {y: true, x: 1.0}\na: {y: true, x: 1}'
    );
    expect(plan).toEqual({ patch: {}, deletions: [] });
    expect(hasConfigPatchChanges(plan)).toBe(false);
    expect(hasConfigPatchChanges(buildConfigPatch('a: 1', '{}'))).toBe(true);
    expect(hasConfigPatchChanges(buildConfigPatch('{}', 'a: 0'))).toBe(true);
  });

  test('prototype-like keys remain own data properties', () => {
    const plan = buildConfigPatch(
      '__proto__: {constructor: 1}\ntoString: 1',
      '__proto__: {constructor: 2}\ntoString: 0'
    );
    expect(JSON.parse(JSON.stringify(plan.patch))).toEqual(
      JSON.parse('{"__proto__":{"constructor":2},"toString":0}')
    );
    expect(Object.getPrototypeOf(plan.patch)).toBeNull();
    expect(buildConfigPatch('__proto__: {constructor: 1}', '{}').deletions).toEqual([
      ['__proto__', 'constructor'],
    ]);
  });

  for (const invalid of [
    'a: [',
    'a: 1\na: 2',
    '',
    'null',
    '[]',
    '42',
    'a: .nan',
    'a: .inf',
    'a: 9007199254740993',
    '? [a, b]\n: 1',
    '1: value',
    'a: &a [*a]',
    'a: !unknown value',
  ]) {
    test(`rejects invalid or non-JSON YAML: ${invalid}`, () => {
      expect(() => buildConfigPatch('{}', invalid)).toThrow();
      expect(() => buildConfigPatch(invalid, '{}')).toThrow();
    });
  }

  for (const key of ['', '.', '..', 'a/b', 'a\\b']) {
    test(`rejects unrepresentable deletion path ${JSON.stringify(key)}`, () => {
      const yaml = `${JSON.stringify(key)}: 1`;
      expect(() => buildConfigPatch(yaml, '{}')).toThrow();
      expect(hasConfigPatchChanges(buildConfigPatch(yaml, yaml))).toBe(false);
    });
  }
});

describe('applyConfigPatch', () => {
  const originalRequest = apiClient.requestRaw;
  const originalRevision = apiClient.getConnectionRevision;
  type RawResponse = Awaited<ReturnType<typeof apiClient.requestRaw>>;
  afterEach(() => {
    apiClient.requestRaw = originalRequest;
    apiClient.getConnectionRevision = originalRevision;
  });
  const response = (etag: unknown = '"v2"', status = 200) =>
    ({ status, headers: { etag }, data: {} }) as RawResponse;
  const condition = (etag: string) => ({ 'If-Match': etag });
  function setup() {
    const calls: unknown[][] = [];
    const revision = spyOn(apiClient, 'getConnectionRevision').mockReturnValue(7);
    const request = spyOn(apiClient, 'requestRaw').mockImplementation(async (config) => {
      calls.push([config.method, config.url, config.data, config.headers]);
      return response(`"v${calls.length + 1}"`);
    });
    return { calls, revision, request };
  }

  test('PATCH and sequential encoded DELETE requests chain response ETags', async () => {
    const { calls } = setup();
    const plan = buildConfigPatch(
      'keep: secret\nchange: 1\n"#?% 空": {__proto__: 1}\nother: 2',
      'keep: secret\nchange: 2'
    );
    await applyConfigPatch(plan, 7, '"v1"');
    expect(calls).toEqual([
      ['PATCH', '/config', { change: 2 }, condition('"v1"')],
      ['DELETE', `/config/${encodeURIComponent('#?% 空')}/__proto__`, undefined, condition('"v2"')],
      ['DELETE', '/config/other', undefined, condition('"v3"')],
    ]);
  });

  test('no-op performs no requests; deletion-only skips PATCH', async () => {
    const { calls } = setup();
    await applyConfigPatch(buildConfigPatch('{}', '{}'), 7, null);
    expect(calls).toEqual([]);
    await applyConfigPatch(buildConfigPatch('a: 1', '{}'), 7, '"v1"');
    expect(calls).toEqual([['DELETE', '/config/a', undefined, condition('"v1"')]]);
  });

  test('empty map PUTs precede deletions and preserve the ETag chain', async () => {
    const { calls } = setup();
    await applyConfigPatch(buildConfigPatch('a: {x: 1}\nb: 2\nc: 1', 'a: {}\nc: 2'), 7, '"v1"');
    expect(calls).toEqual([
      ['PATCH', '/config', { c: 2 }, condition('"v1"')],
      ['PUT', '/config/a', {}, condition('"v2"')],
      ['DELETE', '/config/b', undefined, condition('"v3"')],
    ]);
  });

  test('404 DELETE is idempotent and retains the last known ETag', async () => {
    const { request } = setup();
    request.mockResolvedValueOnce({ status: 404, headers: {}, data: {} } as RawResponse);
    await applyConfigPatch(buildConfigPatch('a: 1\nb: 2', '{}'), 7, '"v1"');
    expect(
      request.mock.calls.map(([config]) => [config.method, config.url, config.headers])
    ).toEqual([
      ['DELETE', '/config/a', condition('"v1"')],
      ['DELETE', '/config/b', condition('"v1"')],
    ]);
    expect(request.mock.calls[0][0].validateStatus!(404)).toBe(true);
    expect(request.mock.calls[0][0].validateStatus!(412)).toBe(false);
  });

  test.each([null, '', '*', 'W/"v1"', '"one", "two"', 'not-an-etag'])(
    'rejects initial condition %j before any write',
    async (etag) => {
      const { request } = setup();
      await expect(applyConfigPatch(buildConfigPatch('{}', 'a: 1'), 7, etag)).rejects.toThrow(
        'ETag'
      );
      expect(request).not.toHaveBeenCalled();
    }
  );

  test.each([undefined, '', '*', 'W/"v2"', '"one", "two"'])(
    'invalid response ETag %j stops subsequent writes without an unconditional retry',
    async (etag) => {
      const { request } = setup();
      request.mockResolvedValueOnce({ status: 200, headers: { etag }, data: {} } as RawResponse);
      await expect(applyConfigPatch(buildConfigPatch('a: 1', 'b: 2'), 7, '"v1"')).rejects.toThrow(
        'ETag'
      );
      expect(request).toHaveBeenCalledTimes(1);
    }
  );

  test('a late external policy reset is preserved by the confirmed ETag', async () => {
    const { request } = setup();
    const before = 'oauth: {providers: {codex: {identity-convergence: {mode: off}}}}';
    const draft = before.replace('mode: off', 'mode: device');
    let serverMode: string | null = null;
    request.mockImplementation(async (config) => {
      expect(config.headers).toEqual(condition('"confirmed-off"'));
      if (config.headers?.['If-Match'] !== '"external-reset"') {
        throw Object.assign(new Error('precondition_failed'), { status: 412 });
      }
      serverMode = 'device';
      return response();
    });
    await expect(
      applyConfigPatch(buildConfigPatch(before, draft), 7, '"confirmed-off"')
    ).rejects.toMatchObject({ status: 412 });
    expect(serverMode).toBeNull();
    expect(request).toHaveBeenCalledTimes(1);
  });

  test('a write between operations rejects the rest without rollback or a new baseline', async () => {
    const { request } = setup();
    request.mockResolvedValueOnce(response('"after-patch"'));
    request.mockImplementationOnce(async (config) => {
      expect(config.headers).toEqual(condition('"after-patch"'));
      throw Object.assign(new Error('precondition_failed'), { status: 412 });
    });
    await expect(
      applyConfigPatch(buildConfigPatch('a: 1\nb: 1\nc: 1', 'a: 2'), 7, '"v1"')
    ).rejects.toMatchObject({ status: 412 });
    expect(request).toHaveBeenCalledTimes(2);
  });

  test('stale connection prevents the first request', async () => {
    const { request } = setup();
    await expect(applyConfigPatch(buildConfigPatch('{}', 'a: 1'), 6, '"v1"')).rejects.toThrow(
      'Connection changed'
    );
    expect(request).not.toHaveBeenCalled();
  });

  test.each(['PATCH', 'PUT', 'DELETE', '404'])(
    'connection change during %s prevents remaining operations',
    async (phase) => {
      const { revision, request } = setup();
      request.mockImplementation(async (config) => {
        if (config.method === (phase === '404' ? 'DELETE' : phase)) revision.mockReturnValue(8);
        return response('"v2"', phase === '404' && config.method === 'DELETE' ? 404 : 200);
      });
      await expect(
        applyConfigPatch(buildConfigPatch('a: {x: 1}\nb: 1\nc: 1\nd: 1', 'a: {}\nd: 2'), 7, '"v1"')
      ).rejects.toThrow('Connection changed');
      expect(request).toHaveBeenCalledTimes(phase === 'PATCH' ? 1 : phase === 'PUT' ? 2 : 3);
    }
  );

  test('PATCH failure stops later writes without rollback', async () => {
    const { request } = setup();
    const failure = new Error('patch failed');
    request.mockRejectedValueOnce(failure);
    await expect(applyConfigPatch(buildConfigPatch('a: 1\nb: 1', 'a: 2'), 7, '"v1"')).rejects.toBe(
      failure
    );
    expect(request).toHaveBeenCalledTimes(1);
  });

  test('partial DELETE failure propagates without rollback or later writes', async () => {
    const { request } = setup();
    const failure = Object.assign(new Error('delete failed'), { status: 500 });
    request
      .mockResolvedValueOnce(response())
      .mockResolvedValueOnce(response())
      .mockRejectedValueOnce(failure);
    await expect(
      applyConfigPatch(buildConfigPatch('a: 1\nb: 2\nc: 3\nd: 1', 'd: 2'), 7, '"v1"')
    ).rejects.toBe(failure);
    expect(request).toHaveBeenCalledTimes(3);
  });

  test.each(['deletions', 'emptyMaps'] as const)(
    'validates all %s paths before any mutation',
    async (field) => {
      const { request } = setup();
      await expect(
        applyConfigPatch({ patch: { a: 1 }, deletions: [], [field]: [['..']] }, 7, '"v1"')
      ).rejects.toThrow();
      expect(request).not.toHaveBeenCalled();
    }
  );
});
