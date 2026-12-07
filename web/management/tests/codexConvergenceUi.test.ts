import { describe, expect, test } from 'bun:test';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { I18nextProvider } from 'react-i18next';
import { MemoryRouter } from 'react-router-dom';
import i18n from '@/i18n';
import { AuthFileDetailsSheet } from '@/features/authFiles/components/AuthFileDetailsSheet';
import type { PrefixProxyEditorState } from '@/features/authFiles/hooks/useAuthFilesPrefixProxyEditor';
import { SectionOAuthBehavior } from '@/features/config/components/sections/SectionOAuthBehavior';
import { findConfigFieldById, searchConfigFields } from '@/features/config/searchIndex';
import { normalizeCodexConvergence } from '@/services/api/codexConvergence';
import { DEFAULT_VISUAL_VALUES } from '@/types/visualConfig';

const english = i18n.cloneInstance({ lng: 'en' });
const render = (child: ReturnType<typeof createElement>) =>
  renderToStaticMarkup(
    createElement(I18nextProvider, { i18n: english }, createElement(MemoryRouter, null, child))
  );
const editor = (
  codexConvergence?: PrefixProxyEditorState['codexConvergence']
): PrefixProxyEditorState => ({
  fileName: 'synthetic.json',
  fileInfoText: '{}',
  loading: false,
  saving: false,
  error: null,
  originalText: '{}',
  rawText: '{}',
  invalidContentPreview: '',
  json: { type: 'codex' },
  providerKey: 'codex',
  prefix: '',
  proxyUrl: '',
  priority: '',
  weight: '',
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
  codexConvergence,
});
const noop = () => {};
const renderSheet = (state: PrefixProxyEditorState, disabled = false) =>
  render(
    createElement(AuthFileDetailsSheet, {
      disableControls: disabled,
      editor: state,
      updatedText: '{}',
      dirty: true,
      onClose: noop,
      onCopyText: noop,
      onSave: noop,
      onChange: noop,
    })
  );
const modeButton = (markup: string) =>
  markup.match(/<button\b[^>]*aria-label="Fingerprint mode"[^>]*>[\s\S]*?<\/button>/)?.[0];

describe('Codex mode controls', () => {
  test.each([
    ['off', null, 'off', 'global'],
    ['off', 'off', 'off', 'credential'],
    ['off', 'device', 'device', 'credential'],
    ['device', null, 'device', 'global'],
    ['device', 'off', 'off', 'credential'],
    ['device', 'device', 'device', 'credential'],
  ] as const)(
    'edits the credential choice in the existing sheet for global=%s credential=%s',
    (global, own, mode, source) => {
      const markup = renderSheet(
        editor({
          summary: normalizeCodexConvergence({
            credential_mode: own,
            global_mode: global,
            effective_mode: mode,
            source,
            editable: true,
            scope: 'ordinary_codex_oauth',
          })!,
          choice: own ?? 'inherit',
          touched: false,
        })
      );
      const trigger = modeButton(markup)!;
      expect(trigger).toContain(english.t(`codex_convergence.${own ?? 'inherit'}`));
      expect(trigger).toContain('aria-haspopup="listbox"');
      expect(trigger).not.toContain('disabled=""');
      const hintId = trigger.match(/aria-describedby="([^"]+)"/)?.[1];
      expect(hintId).toBeDefined();
      expect(markup).toContain(`<span id="${hintId}" hidden="">`);
      expect(markup.match(/<span>Save<\/span>/g)).toHaveLength(1);
      expect(markup).not.toContain('aria-haspopup="dialog"');
    }
  );

  test.each([undefined, 'invalid_credential_policy'])(
    'does not show an invented choice for %s',
    (source) => {
      const summary = source
        ? normalizeCodexConvergence({
            credential_mode: null,
            global_mode: 'off',
            effective_mode: 'off',
            source,
            editable: true,
            scope: 'ordinary_codex_oauth',
          })
        : undefined;
      const markup = renderSheet(
        editor(summary ? { summary, choice: '', touched: false } : undefined)
      );
      const trigger = modeButton(markup)!;
      expect(trigger).toContain(summary ? 'Choose a mode' : 'Current mode unavailable');
      expect(trigger).not.toContain(english.t('codex_convergence.off'));
      expect(trigger).not.toContain(english.t('codex_convergence.inherit'));
      expect(trigger.includes('disabled=""')).toBe(summary === undefined);
    }
  );

  test('an unavailable credential cannot change the mode in the sheet', () => {
    const markup = renderSheet(
      editor({
        summary: {
          credentialMode: null,
          globalMode: 'device',
          effectiveMode: 'off',
          source: 'outside_scope',
          editable: false,
          unavailableReason: 'api_key',
        },
        choice: 'inherit',
        touched: false,
      })
    );
    expect(modeButton(markup)).toContain('disabled=""');
    expect(modeButton(markup)).toContain('Not applicable to this credential');
  });

  test('non-Codex settings do not contain a fingerprint control', () => {
    expect(modeButton(renderSheet({ ...editor(), providerKey: 'claude' }))).toBeUndefined();
  });

  test.each(['saving', 'disabled'])('mode editing stops while %s', (state) => {
    const value = editor({
      summary: {
        credentialMode: 'off',
        globalMode: 'off',
        effectiveMode: 'off',
        source: 'credential',
        editable: true,
      },
      choice: 'off',
      touched: false,
    });
    value.saving = state === 'saving';
    expect(modeButton(renderSheet(value, state === 'disabled'))).toContain('disabled=""');
  });

  test.each(['off', 'device', ''] as const)(
    'global mode %s is a normal draft-backed settings row without a separate save',
    (codexConvergenceMode) => {
      const markup = render(
        createElement(SectionOAuthBehavior, {
          values: { ...DEFAULT_VISUAL_VALUES, codexConvergenceMode },
          disabled: false,
          onChange: noop,
        })
      );
      const row = markup.slice(
        markup.indexOf('id="cfg-field-codexConvergenceMode"'),
        markup.indexOf('id="cfg-field-codexDisableCloaking"')
      );
      expect(row).toContain(english.t('codex_convergence.global_title'));
      expect(row).toContain(
        english.t(`codex_convergence.${codexConvergenceMode || 'choose_mode'}`)
      );
      expect(row).toContain('aria-haspopup="listbox"');
      expect(row).toContain('aria-labelledby=');
      expect(row).toContain('aria-describedby=');
      expect(row).toContain('visually-hidden-focusable');
      expect(row).not.toContain('role="group"');
      expect(row).not.toContain('<span>Save');
      expect(row).not.toContain('<span>Refresh');
      expect(row).not.toContain('role="status"');
    }
  );

  test('supports direct field navigation and YAML-path search', () => {
    expect(findConfigFieldById('codexConvergenceMode')?.sectionId).toBe('advanced');
    expect(
      searchConfigFields('oauth.providers.codex.identity-convergence.mode', (key) =>
        english.t(key)
      ).map((value) => value.fieldId)
    ).toContain('codexConvergenceMode');
  });
});
