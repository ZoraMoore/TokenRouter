/**
 * pelicanFrequency.ts maps named Pelican schedule presets to five-field cron
 * expressions. Reverse lookup normalizes whitespace before comparing the
 * expression with each preset and returns the custom choice when no preset
 * matches the saved schedule.
 */

// Presets and custom intervals share five-field cron expressions. The server
// time zone determines their scheduled execution.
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
