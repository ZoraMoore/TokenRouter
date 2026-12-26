/**
 * userRatePreview.ts computes the display multiplier used by the key and
 * usage views. The test override maps a rate of 0.2 to 0.14 only for user 233
 * in group 8. Every other input retains the supplied rate.
 */

// getUserDisplayRateMultiplier applies the display override for user 233 in
// group 8 only when the original rate is 0.2.
export function getUserDisplayRateMultiplier(
  userID: number | null | undefined,
  groupID: number | null | undefined,
  rate: number,
): number {
  if (userID === 233 && groupID === 8 && rate === 0.2) return 0.14
  return rate
}
