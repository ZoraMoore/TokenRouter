import defaults from '../../../backend/internal/provider/openai_defaults.json'

/**
 * providerDefaults.ts selects the initial prompt and model for provider
 * connection tests from the backend defaults. Model selection follows
 * preference order and returns an empty string when none of the available
 * identifiers matches a preferred model.
 */

// Connection tests share their prompt and ordered model preferences with the
// backend.
export const DEFAULT_PROVIDER_TEST_PROMPT = defaults.test_prompt
export const PREFERRED_PROVIDER_TEST_MODELS: readonly string[] = defaults.test_models

export function defaultProviderTestModel(models: { id: string }[]): string {
  return PREFERRED_PROVIDER_TEST_MODELS.find((id) => models.some((model) => model.id === id)) ?? ''
}
