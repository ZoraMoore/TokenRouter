/**
 * pelicanFrequency.ts converts preset and custom plan frequencies to five-field
 * Cron expressions. Scheduling uses the server timezone, and the same conversion
 * rules let the editor display recognized presets while retaining custom
 * expressions for other frequencies.
 */
// Preset and custom frequencies share the plan's five-field Cron expression;
// execution times use the server timezone.
export const pelicanFrequencies = {
  every15m: '*/15 * * * *',
  every30m: '*/30 * * * *',
  hourly: '0 * * * *',
  every2h: '0 */2 * * *',
  every6h: '0 */6 * * *',
  daily: '0 9 * * *',
} as const

export type PelicanFrequency = keyof typeof pelicanFrequencies | 'custom'

export function frequencyForCron(expression: string): PelicanFrequency {
  const normalized = expression.trim().replace(/\s+/g, ' ')
  return (
    (Object.keys(pelicanFrequencies) as Array<keyof typeof pelicanFrequencies>).find(
      (key) => pelicanFrequencies[key] === normalized,
    ) ?? 'custom'
  )
}
