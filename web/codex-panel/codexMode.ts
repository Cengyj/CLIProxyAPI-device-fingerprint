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
  const text = (key: string) => typeof data[key] === 'string' && data[key].trim();
  const kind = String(data.auth_kind ?? '')
    .trim()
    .toLowerCase();
  return (
    String(data.type ?? data.provider ?? '')
      .trim()
      .toLowerCase() === 'codex' &&
    !text('api_key') &&
    !text('api-key') &&
    (!kind || kind === 'oauth' || kind === 'oauth2') &&
    Boolean(text('access_token') || text('refresh_token'))
  );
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

export function modeReadError(error: unknown) {
  const status = error && typeof error === 'object' && 'status' in error ? error.status : null;
  return status === 404 || status === 412 ? 'codex_identity.changed' : 'codex_identity.read_failed';
}

// Invalidate the hint only. Each tab reads from its own management connection.
export function modeChannel() {
  try {
    return new BroadcastChannel('cpa-codex-mode');
  } catch {
    return undefined;
  }
}
