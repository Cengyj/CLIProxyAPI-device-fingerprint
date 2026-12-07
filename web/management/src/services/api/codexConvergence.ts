import type { AuthFileItem } from '@/types/authFile';
import type { CodexConvergenceMode, CodexConvergenceSummary } from '@/types/codexConvergence';
import { isRecord } from '@/utils/helpers';
import { apiClient } from './client';
import type { AuthFileFieldsPatch } from './authFiles';

export class CodexConvergenceError extends Error {
  constructor(
    readonly code: 'metadata_unavailable' | 'changed' | 'unavailable' | 'readback_changed'
  ) {
    super(code);
  }
}

const isMode = (value: unknown): value is CodexConvergenceMode =>
  value === 'off' || value === 'device';

export function normalizeCodexConvergence(value: unknown): CodexConvergenceSummary | undefined {
  if (!isRecord(value) || value.scope !== 'ordinary_codex_oauth') return undefined;
  const own = value.credential_mode;
  const credentialMode = own == null || own === '' ? null : own;
  if (
    (credentialMode !== null && !isMode(credentialMode)) ||
    !isMode(value.global_mode) ||
    !isMode(value.effective_mode) ||
    typeof value.source !== 'string' ||
    typeof value.editable !== 'boolean'
  )
    return undefined;
  return {
    credentialMode,
    globalMode: value.global_mode,
    effectiveMode: value.effective_mode,
    source: value.source,
    editable: value.editable,
    ...(typeof value.unavailable_reason === 'string'
      ? { unavailableReason: value.unavailable_reason }
      : {}),
  };
}

/** All reads and writes stay on the connection that opened the editor. */
export function captureCodexConvergence(isCurrent: () => boolean = () => true) {
  const revision = apiClient.getConnectionRevision();
  const client = apiClient.captureConnection(isCurrent);
  const check = () => {
    if (!isCurrent() || revision !== apiClient.getConnectionRevision()) {
      throw new DOMException('The management connection changed.', 'AbortError');
    }
  };
  const readCredential = async (file: AuthFileItem) => {
    check();
    const result = await client.get('/credentials', {
      params: { name: file.name, auth_index: file.authIndex },
    });
    check();
    const entries = isRecord(result) && Array.isArray(result.files) ? result.files : [];
    const entry = entries.length === 1 && isRecord(entries[0]) ? entries[0] : undefined;
    const summary = normalizeCodexConvergence(entry?.codex_convergence);
    if (!entry || !summary || entry.name !== file.name) {
      throw new CodexConvergenceError('metadata_unavailable');
    }
    return { summary, selector: typeof entry.id === 'string' && entry.id ? entry.id : file.name };
  };
  return {
    readCredential,
    async saveCredential(
      file: AuthFileItem,
      mode: CodexConvergenceMode | null,
      expected: Pick<CodexConvergenceSummary, 'credentialMode' | 'source'>,
      fields: AuthFileFieldsPatch = {}
    ) {
      const before = await readCredential(file);
      if (!before.summary.editable) throw new CodexConvergenceError('unavailable');
      if (
        before.summary.credentialMode !== expected.credentialMode ||
        (before.summary.source === 'invalid_credential_policy') !==
          (expected.source === 'invalid_credential_policy')
      )
        throw new CodexConvergenceError('changed');
      check();
      // The fields endpoint selects by name/ID; auth_index would become unrelated metadata.
      await client.patch('/credentials/fields', {
        ...fields,
        name: before.selector,
        codex_convergence_mode: mode,
      });
      const after = await readCredential(file);
      if (
        after.summary.credentialMode !== mode ||
        after.summary.source === 'invalid_credential_policy'
      ) {
        throw new CodexConvergenceError('readback_changed');
      }
      return after.summary;
    },
  };
}
