/**
 * userRatePreview.ts selects the display-only rate multiplier for the designated
 * account and group combination. Other inputs retain their supplied rate,
 * allowing consuming key and usage views to apply the preview without changing
 * monetary values returned by the server.
 */
// getUserDisplayRateMultiplier returns the test display multiplier for account
// 233 in group 8, leaving other account and group combinations unchanged.
export function getUserDisplayRateMultiplier(
  userID: number | null | undefined,
  groupID: number | null | undefined,
  rate: number,
): number {
  if (userID === 233 && groupID === 8 && rate === 0.2) return 0.14
  return rate
}
