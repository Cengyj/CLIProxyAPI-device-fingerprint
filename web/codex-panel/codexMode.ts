import { getConfigValue } from '@/services/api/configValue';
import { parseConfigDocument, splitConfigStream } from '@/services/api/configYaml';

export type IdentityMode = 'off' | 'device';
export type CredentialChoice = IdentityMode | 'inherit';

export function readMode(value: unknown): CredentialChoice | undefined {
  if (value == null) return 'inherit';
  if (typeof value !== 'string') return undefined;
  const mode = value.trim().toLowerCase();
  if (!mode) return 'inherit';
  return mode === 'off' || mode === 'device' ? mode : undefined;
}

// Display the default for the ordinary OAuth channel only. A nested SIWC
// grant alone is insufficient, and an API key takes precedence over hints.
export function canEditMode(data: Record<string, unknown>) {
  const text = (key: string) => (typeof data[key] === 'string' ? data[key].trim() : '');
  if (data.auth_kind != null && typeof data.auth_kind !== 'string') return false;
  const kind = text('auth_kind').toLowerCase();
  return (
    text('type').toLowerCase() === 'codex' &&
    !text('api_key') &&
    !text('api-key') &&
    (!kind || kind === 'oauth' || kind === 'oauth2') &&
    Boolean(text('access_token') || text('refresh_token'))
  );
}

// Match the grant fields guarded by the v8 conditional write, including a refresh.
export function matchesCodexGrant(before: Record<string, unknown>, after: Record<string, unknown>) {
  return (
    canEditMode(after) &&
    [
      'access_token',
      'id_token',
      'refresh_token',
      'account_id',
      'accountId',
      'chatgpt_account_id',
      'chatgpt_user_id',
      'chatgptUserId',
    ].every((key) => before[key] === after[key])
  );
}

export function configModeTag(value: unknown): string | undefined {
  return typeof value === 'string' && /^"[a-f0-9]{64}"$/.test(value) ? value : undefined;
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

export async function readGlobalMode(): Promise<IdentityMode | undefined> {
  const raw = await getConfigValue<unknown>(
    '/config/oauth/providers/codex/identity-convergence/mode',
    null
  );
  const mode = readMode(raw);
  return mode === 'inherit' ? 'off' : mode;
}

const modePath = ['oauth', 'providers', 'codex', 'identity-convergence', 'mode'];

export function codexModeInPatch(patch: Record<string, unknown>): IdentityMode | undefined {
  const value = modePath.reduce<unknown>(
    (node, key) =>
      node && typeof node === 'object' && Object.prototype.hasOwnProperty.call(node, key)
        ? (node as Record<string, unknown>)[key]
        : undefined,
    patch
  );
  return value === 'device' || value === 'off' ? value : undefined;
}

export function modeMatchesYaml(expected: IdentityMode, yaml: string) {
  const doc = parseConfigDocument(splitConfigStream(yaml).first);
  return !doc.errors.length && readMode(doc.getIn(modePath)) === expected;
}

export function credentialModeTag(value: unknown): string | undefined {
  return typeof value === 'string' && /^"codex-[0-9a-f]{64}"$/.test(value) ? value : undefined;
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
