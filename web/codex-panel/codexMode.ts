import { isMap, isScalar, type parseDocument } from 'yaml';
import { getConfigValue } from '@/services/api/configValue';
import {
  parseConfigDocument,
  resolveConfigNode,
  splitConfigStream,
} from '@/services/api/configYaml';
import { isRecord } from '@/utils/helpers';

export const codexModes = ['off', 'device', 'session', 'full'] as const;
export type IdentityMode = (typeof codexModes)[number];
export type CredentialChoice = IdentityMode | 'inherit';
export const codexModePath = ['oauth', 'providers', 'codex', 'fingerprint', 'mode'];
export const credentialModeField = 'codex_fingerprint.mode';

// Mirror ParseCodexFingerprintMode. Missing and null inherit only on credentials.
export function readMode(value: unknown): IdentityMode | undefined {
  if (typeof value !== 'string') return undefined;
  const text = value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
  return codexModes.find((mode) => mode === text);
}

export function readCredentialMode(data: Record<string, unknown>): CredentialChoice | undefined {
  if (Object.keys(data).some((key) => key.startsWith('codex_fingerprint.'))) return undefined;
  const fp = data.codex_fingerprint;
  if (fp == null) return 'inherit';
  if (!isRecord(fp) || Object.keys(fp).some((key) => key.startsWith('mode.'))) return undefined;
  return fp.mode == null ? 'inherit' : readMode(fp.mode);
}

export function canEditMode(data: Record<string, unknown>) {
  if (typeof data.type !== 'string' || data.type.trim().toLowerCase() !== 'codex') return false;
  for (const key of ['api_key', 'api-key', 'auth_kind']) {
    const value = data[key];
    if (value == null) continue;
    if (typeof value !== 'string') return false;
    const kind = value.trim().toLowerCase();
    if (kind && (key !== 'auth_kind' || !['oauth', 'oauth2'].includes(kind))) return false;
  }
  return [data, data.siwc].some(
    (part) =>
      isRecord(part) &&
      ['access_token', 'refresh_token', 'id_token'].some(
        (key) => typeof part[key] === 'string' && part[key].trim().length > 0
      )
  );
}

// Recheck both grants. Never confirm an edit just because the new file has the same mode.
export function matchesCodexGrant(before: Record<string, unknown>, after: Record<string, unknown>) {
  const sameGrant = (a: unknown, b: unknown) =>
    a === b ||
    (isRecord(a) &&
      isRecord(b) &&
      [
        'access_token',
        'id_token',
        'refresh_token',
        'account_id',
        'accountId',
        'chatgpt_account_id',
        'chatgpt_user_id',
        'chatgptUserId',
      ].every((key) => a[key] === b[key]));
  return canEditMode(after) && sameGrant(before, after) && sameGrant(before.siwc, after.siwc);
}

export function configModeTag(value: unknown): string | undefined {
  return typeof value === 'string' && /^"[a-f0-9]{64}"$/.test(value) ? value : undefined;
}

// The prefix identifies the nested-field contract. Older panels used a top-level field.
export function credentialModeTag(value: unknown): string | undefined {
  return typeof value === 'string' && /^"codex-fp-[0-9a-f]{64}"$/.test(value) ? value : undefined;
}

export async function readGlobalMode(): Promise<IdentityMode | undefined> {
  const raw = await getConfigValue<unknown>('/config/' + codexModePath.join('/'), 'off');
  return readMode(raw);
}

export function codexModeInPatch(patch: Record<string, unknown>): IdentityMode | undefined {
  const value = codexModePath.reduce<unknown>(
    (node, key) =>
      isRecord(node) && Object.prototype.hasOwnProperty.call(node, key) ? node[key] : undefined,
    patch
  );
  return readMode(value);
}

// Undefined denotes an unreadable path. An empty selection means an invalid
// leaf can be corrected without replacing any parent objects.
export function readVisualMode(
  doc: ReturnType<typeof parseDocument>
): IdentityMode | '' | undefined {
  if (doc.errors.length) return undefined;
  for (let i = 0; i < codexModePath.length; i++) {
    const parent = resolveConfigNode(doc, codexModePath.slice(0, i));
    if (parent === undefined || parent === null || (isScalar(parent) && parent.value === null))
      return 'off';
    if (!isMap(parent)) return undefined;
    for (let end = i + 2; end <= codexModePath.length; end++) {
      if (parent.has(codexModePath.slice(i, end).join('.'))) return undefined;
    }
    if (!parent.has(codexModePath[i])) return 'off';
  }
  const leaf = resolveConfigNode(doc, codexModePath);
  return (isScalar(leaf) && readMode(leaf.value)) || '';
}

// Removing a YAML setting and explicitly writing off have different readbacks.
type GlobalEdit = IdentityMode | 'removed';

function yamlChoice(yaml: string): GlobalEdit | undefined {
  const doc = parseConfigDocument(splitConfigStream(yaml).first);
  const mode = readVisualMode(doc);
  if (!mode) return undefined;
  return doc.hasIn(codexModePath) ? mode : 'removed';
}

export function sourceModeChange(previous: string, draft: string): GlobalEdit | undefined {
  const next = yamlChoice(draft);
  return next === yamlChoice(previous) ? undefined : next;
}

export function modeMatchesYaml(expected: GlobalEdit, yaml: string) {
  return yamlChoice(yaml) === expected;
}

// A failed write may leave the original version intact. Its unchanged YAML
// is a valid base for recovering a draft, but cannot prove a committed edit.
export function canRecheckMode(
  previous: string | null,
  original: string,
  current: { etag: string | null; yaml: string }
): boolean {
  return (
    Boolean(configModeTag(current.etag)) && (current.etag !== previous || current.yaml === original)
  );
}

// An interrupted write may already have reached persistence. Never replay it on verify.
export function credentialModeIssue(error: unknown, operation: 'read' | 'write' = 'write') {
  const status = error && typeof error === 'object' && 'status' in error ? error.status : null;
  if (status === 404 || status === 412) return 'changed';
  if (
    operation === 'write' &&
    typeof status === 'number' &&
    status >= 400 &&
    status < 500 &&
    status !== 408
  )
    return 'rejected';
  return 'unconfirmed';
}

// Each editor owns its reads. Focus may join a check, but a save or a
// cross-tab invalidation must supersede all earlier results.
export function createModeReader(
  read: () => Promise<IdentityMode | undefined>,
  update: (mode: IdentityMode | undefined) => void
) {
  let pending: Promise<IdentityMode | undefined> | undefined;
  return (policy?: 'fresh') => {
    if (pending && policy !== 'fresh') return pending;
    const request = read()
      .catch(() => undefined)
      .then((mode) => {
        if (pending !== request) return undefined;
        pending = undefined;
        update(mode);
        return mode;
      });
    pending = request;
    return request;
  };
}

// Invalidate the hint only. Each tab reads from its own management connection.
export function modeChannel() {
  try {
    return new BroadcastChannel('cpa-codex-mode');
  } catch {
    return undefined;
  }
}
