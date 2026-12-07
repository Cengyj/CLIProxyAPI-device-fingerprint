export type CodexConvergenceMode = 'off' | 'device';
export type CodexConvergenceChoice = 'inherit' | CodexConvergenceMode;

/** A non-sensitive observation of the ordinary OAuth branch, never a token document. */
export interface CodexConvergenceSummary {
  credentialMode: CodexConvergenceMode | null;
  globalMode: CodexConvergenceMode;
  effectiveMode: CodexConvergenceMode;
  source: string;
  editable: boolean;
  unavailableReason?: string;
}
