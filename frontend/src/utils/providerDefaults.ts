import defaults from '../../../backend/internal/provider/openai_defaults.json'

/**
 * providerDefaults.ts defines the preferred models and prompt shared by
 * connection-test callers. Centralized defaults keep the frontend's initial
 * selections consistent with the backend test behavior while allowing callers to
 * apply their platform-specific model choice.
 */

// Connection tests share their prompt and preferred model with the backend so
// both sides use the same test defaults.
export const DEFAULT_PROVIDER_TEST_PROMPT = defaults.test_prompt
export const PREFERRED_PROVIDER_TEST_MODELS: readonly string[] = defaults.test_models

export function defaultProviderTestModel(models: { id: string }[]): string {
  return PREFERRED_PROVIDER_TEST_MODELS.find((id) => models.some((model) => model.id === id)) ?? ''
}
