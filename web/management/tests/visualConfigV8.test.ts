import { readFileSync } from 'node:fs';
import { describe, expect, test } from 'bun:test';
import { parse as parseYaml } from 'yaml';
import { CONFIG_FIELD_SEARCH_INDEX } from '../src/features/config/searchIndex';
import { FIELD_VALUE_KEYS } from '../src/features/config/constants';
import { DEFAULT_VISUAL_VALUES, type VisualConfigValues } from '../src/types/visualConfig';
import { readCommercialModeFromYaml } from '../src/features/config/hooks/useConfigDocument';
import {
  parseDisableImageGenerationMode,
  parseRoutingStrategy,
} from '../src/hooks/useVisualConfig';
import { buildConfigPatch } from '../src/services/api/configPatch';
import { runVisualConfig } from './helpers/visualConfig';

const fixture = readFileSync(new URL('./fixtures/visualConfig-v8.yaml', import.meta.url), 'utf8');

describe('v8 visual config contract', () => {
  test('reads nested values without losing explicit false and zero', () => {
    const config = runVisualConfig(fixture);
    expect(config.visualValues).toMatchObject({
      host: 'localhost',
      port: '8317',
      apiKeysText: 'fixture-client',
      commercialMode: false,
      wsAuth: false,
      requestRetry: '0',
      maxRetryCredentials: '0',
      maxRetryInterval: '0',
      authAutoRefreshWorkers: '0',
      logsMaxTotalSizeMb: '0',
      errorLogsMaxFiles: '0',
      antigravitySignatureCacheEnabled: false,
      quotaAntigravityCredits: false,
      codexHeaderUserAgent: 'fixture-oauth-agent',
      streaming: { keepaliveSeconds: '0', bootstrapRetries: '0', nonstreamKeepaliveInterval: '0' },
    });
    expect(config.visualValues).not.toHaveProperty('quotaSwitchProject');
    expect(config.visualValues).not.toHaveProperty('quotaSwitchPreviewModel');
    expect(parseYaml(fixture)).not.toHaveProperty('quota-exceeded');
    expect(config.visualDirty).toBe(false);
    expect(parseYaml(config.applyVisualChangesToYaml(fixture))).toEqual(parseYaml(fixture));
  });

  test('client key writes and deletion never replace upstream provider groups', () => {
    for (const apiKeysText of ['new-fixture-client', '']) {
      const config = runVisualConfig(fixture, [{ apiKeysText }]);
      const output = parseYaml(config.applyVisualChangesToYaml(fixture));
      expect(output['api-keys']).toEqual(parseYaml(fixture)['api-keys']);
      expect(output.access?.['api-keys']).toEqual(apiKeysText ? [apiKeysText] : undefined);
    }
    expect(runVisualConfig('api-keys:\n  codex: []\n').visualValues.apiKeysText).toBe('');
  });

  test('client key edits keep unchanged YAML lines and comments even when indices shift', () => {
    const before = [
      'access:',
      '  api-keys:',
      '    # client list',
      '    - "fixture-a" # first',
      "    - 'fixture-b' # second",
      '    - "fixture-c" # third',
      '',
    ].join('\n');
    const apply = (keys: string[]) =>
      runVisualConfig(before, [{ apiKeysText: keys.join('\n') }]).applyVisualChangesToYaml(before);
    expect(apply(['fixture-a', 'fixture-new', 'fixture-c'])).toBe(
      before.replace('fixture-b', 'fixture-new')
    );
    expect(apply(['fixture-b', 'fixture-c', 'fixture-new'])).toBe(
      before.replace('    - "fixture-a" # first\n', '') + '    - fixture-new\n'
    );
  });

  test('replacing a tagged non-string client key writes a string and retains its comment', () => {
    const before = 'access:\n  api-keys:\n    - !!int 42 # changed\n    - !!str keep # unchanged\n';
    const output = runVisualConfig(before, [{ apiKeysText: '123\nkeep' }]).applyVisualChangesToYaml(
      before
    );
    expect(parseYaml(output).access['api-keys']).toEqual(['123', 'keep']);
    expect(output).toContain('# changed');
    expect(output).toContain('!!str keep # unchanged');
  });

  test('reordering client keys with repeated anchors preserves external alias targets', () => {
    const before = [
      'access:',
      '  api-keys:',
      '    - &client fixture-a # first',
      '    - *client',
      '    - &client fixture-b # second',
      'external: *client',
      '',
    ].join('\n');
    const keys = ['fixture-b', 'fixture-a', 'fixture-a'];
    const output = runVisualConfig(before, [
      { apiKeysText: keys.join('\n') },
    ]).applyVisualChangesToYaml(before);
    expect(parseYaml(output)).toEqual({ access: { 'api-keys': keys }, external: 'fixture-b' });
    expect(output).toContain('external: *client');
    expect(output).toContain('# first');
    expect(output).toContain('# second');
  });

  test('OAuth edits stay OAuth-only and preserve unmoved routing and plugin fields', () => {
    const config = runVisualConfig(fixture, [
      {
        codexHeaderUserAgent: 'new-oauth-agent',
        antigravitySensitiveWords: [],
        quotaAntigravityCredits: true,
      },
    ]);
    const original = parseYaml(fixture);
    const output = parseYaml(config.applyVisualChangesToYaml(fixture));
    expect(output['api-keys']).toEqual(original['api-keys']);
    expect(output.routing).toEqual(original.routing);
    expect(output.plugins).toEqual(original.plugins);
    expect(output).not.toHaveProperty('quota-exceeded');
    expect(output.oauth.providers.codex['header-defaults']['user-agent']).toBe('new-oauth-agent');
    expect(output.oauth.providers.antigravity['sensitive-words']).toBeUndefined();
    expect(output.oauth.providers.antigravity['antigravity-credits']).toBe(true);
    expect(output['codex-header-defaults']).toBeUndefined();
  });

  test('writes zero and false to v8 paths on the latest document while preserving unknown payload data', () => {
    const baseline = fixture
      .replace('request-retry: 0', 'request-retry: 2')
      .replace('ws-auth: false', 'ws-auth: true');
    const initial = runVisualConfig(baseline);
    const rule = initial.visualValues.payloadDefaultRules[0];
    const config = runVisualConfig(baseline, [
      {
        requestRetry: '0',
        wsAuth: false,
        payloadDefaultRules: [{ ...rule, params: [{ ...rule.params[0], value: '1' }] }],
      },
    ]);
    const latest = baseline.replace('future-rule: keep', 'future-rule: server-update');
    const outputText = config.applyVisualChangesToYaml(latest);
    const output = parseYaml(outputText);
    expect(output.routing.retry['request-retry']).toBe(0);
    expect(output.oauth.providers.aistudio['ws-auth']).toBe(false);
    expect(output.requests.payload['future-section']).toEqual({ enabled: false });
    expect(output.requests.payload.default[0]).toMatchObject({
      'future-rule': 'server-update',
      params: { temperature: 1 },
      models: [{ name: 'fixture-model', 'future-model': 'keep' }],
    });
    expect(outputText).toContain('# v8 visual editor fixture');
    expect(output['future-root']).toEqual({ unknown: 'keep' });
    expect(output.payload).toBeUndefined();
  });

  const nullRouting = 'config-version: 8\nserver: {port: 8317}\nrouting: null\n';
  const nullRoutingCases: [string, Partial<VisualConfigValues>, Record<string, unknown>][] = [
    ['request retry', { requestRetry: '3' }, { retry: { 'request-retry': 3 } }],
    ['retry credentials', { maxRetryCredentials: '4' }, { retry: { 'max-retry-credentials': 4 } }],
    ['retry interval', { maxRetryInterval: '5' }, { retry: { 'max-retry-interval': 5 } }],
    ['force prefix', { forceModelPrefix: true }, { 'force-model-prefix': true }],
    ['cooling', { disableCooling: true }, { cooldown: { 'disable-cooling': true } }],
    ['strategy', { routingStrategy: 'fill-first' }, { strategy: 'fill-first' }],
    ['session affinity', { routingSessionAffinity: true }, { 'session-affinity': true }],
    [
      'rebind policy',
      { routingSessionAffinityRebindOn: 'never' },
      { 'session-affinity-rebind-on': 'never' },
    ],
    ['affinity TTL', { routingSessionAffinityTTL: '1h' }, { 'session-affinity-ttl': '1h' }],
  ];

  for (const [name, patch, expectedRouting] of nullRoutingCases) {
    test(`null routing accepts ${name} without losing other edits`, () => {
      const config = runVisualConfig(nullRouting, [{ port: '9000', ...patch }]);
      const output = parseYaml(config.applyVisualChangesToYaml(nullRouting));
      expect(output).toEqual({
        'config-version': 8,
        server: { port: 9000 },
        routing: expectedRouting,
      });
    });
  }

  test('normalizes null routing in the latest document and writes explicit zero and false', () => {
    const baseline = `config-version: 8
server: {port: 8317}
routing:
  force-model-prefix: true
  retry: {request-retry: 3, max-retry-credentials: 4, max-retry-interval: 5}
  cooldown: {disable-cooling: true}
`;
    const config = runVisualConfig(baseline, [
      {
        port: '9000',
        requestRetry: '0',
        maxRetryCredentials: '0',
        maxRetryInterval: '0',
        forceModelPrefix: false,
        disableCooling: false,
      },
    ]);
    const output = parseYaml(config.applyVisualChangesToYaml(nullRouting));
    expect(output.server.port).toBe(9000);
    expect(output.routing).toEqual({
      'force-model-prefix': false,
      retry: { 'request-retry': 0, 'max-retry-credentials': 0, 'max-retry-interval': 0 },
      cooldown: { 'disable-cooling': false },
    });
  });

  test('preserves null routing when routing fields are not edited', () => {
    expect(parseYaml(runVisualConfig(nullRouting).applyVisualChangesToYaml(nullRouting))).toEqual(
      parseYaml(nullRouting)
    );
    const config = runVisualConfig(nullRouting, [{ port: '9000' }]);
    expect(parseYaml(config.applyVisualChangesToYaml(nullRouting))).toEqual({
      'config-version': 8,
      server: { port: 9000 },
      routing: null,
    });
  });

  test('server changes to untouched visual fields win over the loaded snapshot', () => {
    const loaded =
      'requests:\n  proxy-url: http://old.test\nobservability:\n  logs:\n    debug: false\n';
    const config = runVisualConfig(loaded, [{ proxyUrl: 'http://localhost:8080' }]);
    const latest = loaded.replace('debug: false', 'debug: true');
    expect(parseYaml(config.applyVisualChangesToYaml(latest))).toEqual({
      observability: { logs: { debug: true } },
      requests: { 'proxy-url': 'http://localhost:8080' },
    });
  });

  test('rebind model identifiers stay strings only at their typed patch path', () => {
    const field = 'session-affinity-rebind-on-models';
    const terms = ['001', '+400', '1e3', 'TRUE', 'model:*', '001'];
    const list = '[001, +400, 1e3, TRUE, "model:*", 001]';
    for (const source of [
      `routing: {${field}: ${list}}`,
      `id: &id 001\nrouting: {${field}: ${list.replace('001', '*id')}}`,
      `ids: &ids ${list}\nrouting: {${field}: *ids}`,
      `defaults: &defaults {${field}: ${list}, other: 42}\nrouting: *defaults`,
    ]) {
      const config = runVisualConfig(source, [
        { routingSessionAffinityRebindOnModels: [...terms, '1'] },
      ]);
      expect(runVisualConfig(source).visualValues.routingSessionAffinityRebindOnModels).toEqual(
        terms
      );
      expect(buildConfigPatch(source, config.applyVisualChangesToYaml(source))).toEqual({
        patch: { routing: { [field]: [...terms, '1'] } },
        deletions: [],
      });
      const unrelated = runVisualConfig(source, [{ host: 'localhost' }]);
      expect(buildConfigPatch(source, unrelated.applyVisualChangesToYaml(source)).patch).toEqual({
        server: { host: 'localhost' },
      });
    }
    const anchored = `ids: &ids [001]\nrouting: {${field}: *ids}`;
    expect(buildConfigPatch(anchored, anchored.replace('001', '002')).patch).toEqual({
      ids: [2],
      routing: { [field]: ['002'] },
    });
    expect(buildConfigPatch(anchored, anchored.replace('001', '1')).patch).toEqual({
      routing: { [field]: ['1'] },
    });
  });

  test('rebind edits refuse to rewrite anchor definitions or their consumers', () => {
    const models = 'session-affinity-rebind-on-models';
    for (const source of [
      `routing: &shared {${models}: [001]}\nother: *shared`,
      `routing: {${models}: &shared [001]}\nother: *shared`,
      `routing: {${models}: [&shared 001]}\nother: *shared`,
    ]) {
      // A concurrent document can introduce sharing without changing the resolved list.
      for (const baseline of [source, `routing: {${models}: [001]}`]) {
        const config = runVisualConfig(baseline, [{ routingSessionAffinityRebindOnModels: [] }]);
        expect(() => config.applyVisualChangesToYaml(source)).toThrow(
          expect.objectContaining({ reason: 'unsafe_yaml_structure' })
        );
      }
    }
    const source = 'routing: {session-affinity-rebind-on: &shared quota}\nother: *shared';
    const config = runVisualConfig(source, [{ routingSessionAffinityRebindOn: 'never' }]);
    expect(() => config.applyVisualChangesToYaml(source)).toThrow(
      expect.objectContaining({ reason: 'unsafe_yaml_structure' })
    );
  });

  test('rebind policy displays the runtime fallback without rewriting a custom spelling', () => {
    for (const [raw, expected] of [
      ['future', 'any'],
      [' QUOTA ', 'quota'],
      ['Never', 'never'],
    ]) {
      const yaml = `routing: {session-affinity-rebind-on: '${raw}'}`;
      const config = runVisualConfig(yaml, [{ port: '8317' }]);
      expect(config.visualValues.routingSessionAffinityRebindOn).toBe(expected);
      expect(
        parseYaml(config.applyVisualChangesToYaml(yaml)).routing['session-affinity-rebind-on']
      ).toBe(raw);
    }
  });

  test('routing strategy aliases and weighted-round-robin writes', () => {
    for (const [input, expected] of [
      ['weightedroundrobin', 'weighted-round-robin'],
      ['wrr', 'weighted-round-robin'],
      ['fillfirst', 'fill-first'],
      ['ff', 'fill-first'],
      [undefined, 'round-robin'],
    ] as const) {
      expect(parseRoutingStrategy(input)).toBe(expected);
    }
    const yaml = 'routing:\n  strategy: round-robin\n';
    const config = runVisualConfig(yaml, [{ routingStrategy: 'weighted-round-robin' }]);
    expect(parseYaml(config.applyVisualChangesToYaml(yaml))).toEqual({
      routing: { strategy: 'weighted-round-robin' },
    });
  });

  test('disable-image-generation reads and writes passthrough', () => {
    expect(parseDisableImageGenerationMode('passthrough')).toBe('passthrough');
    const yaml = 'multimedia:\n  disable-image-generation: false\n';
    const config = runVisualConfig(yaml, [{ disableImageGeneration: 'passthrough' }]);
    expect(parseYaml(config.applyVisualChangesToYaml(yaml))).toEqual({
      multimedia: { 'disable-image-generation': 'passthrough' },
    });
  });

  test('commercial mode warning detection uses server.commercial-mode only', () => {
    expect(readCommercialModeFromYaml('server: {commercial-mode: true}')).toBe(true);
    expect(readCommercialModeFromYaml(fixture)).toBe(false);
    expect(readCommercialModeFromYaml('commercial-mode: true')).toBe(false);
    expect(readCommercialModeFromYaml('server: null')).toBe(false);
    expect(readCommercialModeFromYaml('server: [')).toBe(false);
  });

  test('an unrelated visual draft preserves a separately saved convergence mode', () => {
    const baseline =
      'oauth:\n  providers:\n    codex:\n      identity-convergence:\n        mode: off\n';
    const draft = runVisualConfig(baseline, [{ requestRetry: '3' }]);
    const latest = baseline.replace('mode: off', 'mode: device');
    const output = parseYaml(draft.applyVisualChangesToYaml(latest));
    expect(output.oauth.providers.codex['identity-convergence'].mode).toBe('device');
    expect(output.routing.retry['request-retry']).toBe(3);
  });
});

describe('v8 scalar read/write path parity', () => {
  const numericFields = new Set([
    'tlsHandshakeTimeoutSeconds',
    'maxRequestBodyBytes',
    'port',
    'errorLogsMaxFiles',
    'logsMaxTotalSizeMb',
    'redisUsageQueueRetentionSeconds',
    'requestRetry',
    'maxRetryCredentials',
    'maxRetryInterval',
    'authAutoRefreshWorkers',
    'transientErrorCooldownSeconds',
    'antigravityConnectionPoolMaxIdleConnsPerHost',
    'codexLiveMediaRelayMaxSessions',
    'codexLiveMediaRelayUDPPortMin',
    'codexLiveMediaRelayUDPPortMax',
  ]);
  for (const entry of CONFIG_FIELD_SEARCH_INDEX) {
    const field = FIELD_VALUE_KEYS[entry.fieldId][0];
    if (field.includes('.') || !entry.yamlKeys) continue;
    const key = field as keyof VisualConfigValues;
    const initial = DEFAULT_VISUAL_VALUES[key];
    if (typeof initial !== 'string' && typeof initial !== 'boolean') continue;
    test(`${field} reads and writes ${entry.yamlKeys.join('.')}`, () => {
      const baseline = runVisualConfig(fixture).visualValues[key];
      const value =
        typeof baseline === 'boolean'
          ? !baseline
          : numericFields.has(field)
            ? '1'
            : field === 'routingSessionAffinityRebindOn'
              ? 'quota'
              : field === 'routingStrategy'
                ? 'fill-first'
                : field === 'disableImageGeneration'
                  ? 'chat'
                  : field === 'codexConvergenceMode'
                    ? 'device'
                    : 'fixture-updated';
      const config = runVisualConfig(fixture, [{ [field]: value }]);
      const output = config.applyVisualChangesToYaml(fixture);
      const path = [...entry.yamlKeys!];
      if (field === 'tlsEnable') path.push('enable');
      if (field === 'pluginsEnabled') path.push('enabled');
      const expected =
        field === 'apiKeysText' ? [value] : numericFields.has(field) ? Number(value) : value;
      expect(
        path.reduce<unknown>(
          (node, key) => (node as Record<string, unknown>)[key],
          parseYaml(output)
        )
      ).toEqual(expected);
      expect(runVisualConfig(output).visualValues[key]).toEqual(value);
    });
  }
});

describe('Codex fingerprint mode in the shared config draft', () => {
  const yaml = (mode: string) =>
    `oauth:\n  providers:\n    codex:\n      identity-convergence:\n        mode: ${mode}\n`;

  test.each([
    ['{}', 'off'],
    [yaml('null'), 'off'],
    [yaml('""'), 'off'],
    [yaml('"  "'), 'off'],
    [yaml('off'), 'off'],
    [yaml('device'), 'device'],
    [yaml('" DeViCe "'), 'device'],
  ] as const)('reads %s as %s without creating an edit', (source, mode) => {
    const config = runVisualConfig(source);
    expect(config.visualValues.codexConvergenceMode).toBe(mode);
    expect(config.visualDirty).toBe(false);
    expect(parseYaml(config.applyVisualChangesToYaml(source))).toEqual(parseYaml(source));
  });

  test('mode and another setting share one minimal v8 config patch', () => {
    const source = `${yaml('off')}        keep-product: desktop\n      header-defaults: {user-agent: keep}\n    other: {value: keep}\nplugins: {configs: {fixture: {secret: unchanged}}}\n`;
    const config = runVisualConfig(source, [{ codexConvergenceMode: 'device', debug: true }]);
    expect([...config.visualDirtyFields].sort()).toEqual(['codexConvergenceMode', 'debug']);
    const output = config.applyVisualChangesToYaml(source);
    expect(buildConfigPatch(source, output)).toEqual({
      patch: {
        oauth: { providers: { codex: { 'identity-convergence': { mode: 'device' } } } },
        observability: { logs: { debug: true } },
      },
      deletions: [],
    });
    const expected = parseYaml(source);
    expected.oauth.providers.codex['identity-convergence'].mode = 'device';
    expected.observability = { logs: { debug: true } };
    expect(parseYaml(output)).toEqual(expected);
    const readback = runVisualConfig(output);
    expect(readback.visualValues.codexConvergenceMode).toBe('device');
    expect(readback.visualDirty).toBe(false);
  });

  test('reverting a mode choice clears its dirty state', () => {
    const source = yaml('device');
    const config = runVisualConfig(source, [
      { codexConvergenceMode: 'off' },
      { codexConvergenceMode: 'device' },
    ]);
    expect(config.visualDirty).toBe(false);
    expect(buildConfigPatch(source, config.applyVisualChangesToYaml(source))).toEqual({
      patch: {},
      deletions: [],
    });
  });

  test.each(['full', 'true', '1', '[device]', '{mode: device}'])(
    'preserves unsupported value %s when editing another setting',
    (raw) => {
      const source = yaml(raw);
      const config = runVisualConfig(source, [{ debug: true }]);
      expect(config.visualValues.codexConvergenceMode).toBe('');
      const output = config.applyVisualChangesToYaml(source);
      expect(parseYaml(output).oauth).toEqual(parseYaml(source).oauth);
      expect(buildConfigPatch(source, output)).toEqual({
        patch: { observability: { logs: { debug: true } } },
        deletions: [],
      });
    }
  );

  test('an explicit choice repairs an invalid scalar without accepting unsupported output modes', () => {
    const source = yaml('full');
    const config = runVisualConfig(source, [{ codexConvergenceMode: 'off' }]);
    expect(
      parseYaml(config.applyVisualChangesToYaml(source)).oauth.providers.codex[
        'identity-convergence'
      ].mode
    ).toBe('off');
    const invalidDraft = runVisualConfig(yaml('off'), [{ codexConvergenceMode: '' }]);
    expect(() => invalidDraft.applyVisualChangesToYaml(yaml('off'))).toThrow(
      'Invalid Codex fingerprint mode'
    );
  });

  test.each([
    'oauth: null',
    'oauth: {providers: null}',
    'oauth: {providers: {codex: null}}',
    'oauth: {providers: {codex: {identity-convergence: null}}}',
  ])('creates only the edited path through a default section: %s', (source) => {
    const config = runVisualConfig(source, [{ codexConvergenceMode: 'device' }]);
    expect(parseYaml(config.applyVisualChangesToYaml(source))).toEqual({
      oauth: { providers: { codex: { 'identity-convergence': { mode: 'device' } } } },
    });
  });

  test('reads a shared scalar but does not mutate its alias users', () => {
    const source = `shared: &mode device\n${yaml('*mode')}`;
    expect(runVisualConfig(source).visualValues.codexConvergenceMode).toBe('device');
    const config = runVisualConfig(source, [{ codexConvergenceMode: 'off' }]);
    expect(() => config.applyVisualChangesToYaml(source)).toThrow();
  });
});
