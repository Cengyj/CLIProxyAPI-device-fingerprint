/**
 * Configuration file API (/config.yaml).
 */

import { apiClient } from './client';

/** Require one strong entity tag, never an unconditional write or If-Match: *. */
export function requireConfigETag(value: unknown): string {
  if (typeof value !== 'string' || !/^"[^"\s]*"$/.test(value)) {
    throw new Error('Missing or invalid config ETag');
  }
  return value;
}

async function fetchConfigYamlSnapshot() {
  const response = await apiClient.getRaw('/config.yaml', {
    responseType: 'arraybuffer',
    headers: { Accept: 'application/yaml, text/yaml, text/plain' },
  });
  const data: unknown = response.data;
  const etag: unknown = response.headers?.etag;
  const tag = typeof etag === 'string' ? etag : null;
  if (!(data instanceof ArrayBuffer)) throw new Error('Invalid config YAML response');
  const bytes = new Uint8Array(data);
  const encoding =
    bytes[0] === 0xff && bytes[1] === 0xfe
      ? 'utf-16le'
      : bytes[0] === 0xfe && bytes[1] === 0xff
        ? 'utf-16be'
        : 'utf-8';
  const yaml = new TextDecoder(encoding, { fatal: true, ignoreBOM: true }).decode(bytes);
  return { yaml, etag: tag, encoding } as const;
}

export const configFileApi = {
  fetchConfigYamlSnapshot,

  async fetchConfigYaml(): Promise<string> {
    return (await fetchConfigYamlSnapshot()).yaml;
  },

  async saveConfigYaml(
    content: string,
    etag: string | null,
    encoding: 'utf-16le' | 'utf-16be' | 'utf-8' = 'utf-8'
  ): Promise<void> {
    const condition = requireConfigETag(etag);
    let body: string | ArrayBuffer = content;
    if (encoding !== 'utf-8') {
      // UTF-16 config files are identified by their BOM on the backend.
      const text = content.startsWith('\uFEFF') ? content : '\uFEFF' + content;
      body = new ArrayBuffer(2 * text.length);
      const view = new DataView(body);
      for (let i = 0; i < text.length; i++) {
        view.setUint16(2 * i, text.charCodeAt(i), encoding === 'utf-16le');
      }
    }
    await apiClient.put('/config.yaml', body, {
      headers: {
        'If-Match': condition,
        'Content-Type': 'application/yaml',
        Accept: 'application/json, text/plain, */*',
      },
    });
  },
};
